// SPDX-License-Identifier: MIT

package handshake

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
)

var user = secure.NewLogin("Administrator", "s3cret")

// secretIn checks that nothing of the login is in a text.
func secretIn(t *testing.T, what, text string) {
	t.Helper()
	if strings.Contains(text, user.User()) || strings.Contains(text, user.Password()) {
		t.Errorf("%s shows the login: %s", what, text)
	}
}

// login lets a client that the server does not know log in once.
func login(t *testing.T, c *Client, s *Server, l secure.Login) (about secure.Connection, o Outcome, server end, err error) {
	t.Helper()
	a, b := tcp(t)
	done := make(chan end)
	go func() {
		conn, about, err := s.Accept(t.Context(), b, 5*time.Second, may(func(id ams.NetID, login bool) bool { return login && id == plc }))
		done <- end{conn, about, err}
	}()
	about, o, err = c.Login(t.Context(), a, 5*time.Second, plc, l)
	server = <-done
	return about, o, server, err
}

func TestLogin(t *testing.T) {
	own, peer := testcert.New(t, nil), testcert.New(t, nil)
	w := fingerprints(own, peer)
	w.s.Peers = nil
	var asked []secure.LoginRequest
	w.s.Login = func(_ context.Context, r secure.LoginRequest) bool {
		asked = append(asked, r)
		return r.Login.Is(user.User(), user.Password())
	}
	c, err := NewClient(w.c, "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(w.s)
	if err != nil {
		t.Fatal(err)
	}
	connect := func() (client, server error) {
		a, b := tcp(t)
		done := make(chan error)
		go func() {
			_, _, err := s.Accept(t.Context(), b, 5*time.Second, may(func(ams.NetID, bool) bool { return true }))
			done <- err
		}()
		_, _, err := c.Connect(t.Context(), a, 5*time.Second, plc)
		return err, <-done
	}
	if err, _ := connect(); !errors.Is(err, secure.RefusedCertificate) {
		t.Errorf("before the login: %v", err)
	}
	_, o, server, err := login(t, c, s, secure.NewLogin(user.User(), "s3cret2"))
	if o != Refused || !errors.Is(err, secure.RefusedLogin) || !errors.Is(server.err, secure.RefusedLogin) || server.conn != nil {
		t.Errorf("wrong password: %v, %v, %v", o, err, server.err)
	}
	secretIn(t, "the error of the client", err.Error())
	secretIn(t, "the error of the server", server.err.Error())
	if err, _ := connect(); !errors.Is(err, secure.RefusedCertificate) {
		t.Errorf("after a refused login: %v", err)
	}
	about, _, server, err := login(t, c, s, user)
	if err != nil || server.err != nil || about.Router != router || server.about.Router != plc {
		t.Errorf("%+v, %v, %v", about, err, server.err)
	}
	if err, other := connect(); err != nil || other != nil {
		t.Errorf("after the login: %v, %v", err, other)
	}
	if _, _, _, err := login(t, c, s, user); err != nil || len(s.learned[plc]) != 1 { // once more
		t.Errorf("%v, %+v", err, s.learned)
	}
	if len(asked) != 3 || asked[1].NetID != plc || asked[1].Fingerprint != own.Fingerprint() || !asked[1].Remote.IsLoopback() || asked[1].Hostname != "client" {
		t.Errorf("%d requests", len(asked))
	}
	// Nothing that prints a request has the login.
	var log bytes.Buffer
	slog.New(slog.NewJSONHandler(&log, nil)).Info("x", "request", asked[1], "login", user)
	slog.New(slog.NewTextHandler(&log, nil)).Info("x", "request", asked[1], "login", user)
	text, err := json.Marshal(asked[1])
	if err != nil {
		t.Fatal(err)
	}
	secretIn(t, "slog", log.String())
	secretIn(t, "JSON", string(text))
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		secretIn(t, verb, fmt.Sprintf(verb, user)+fmt.Sprintf(verb, &user)+fmt.Sprintf(verb, asked[1]))
	}
	// Another NetID has no route here, so its certificate is not trusted either.
	clear(s.failed.last)
	a, b := tcp(t)
	refused := make(chan error)
	go func() {
		_, _, err := s.Accept(t.Context(), b, 5*time.Second, may(func(ams.NetID, bool) bool { return false }))
		refused <- err
	}()
	_, o, err = c.Login(t.Context(), a, 5*time.Second, router, user)
	if serverErr := <-refused; !errors.Is(err, secure.ErrRefused) || o != Unknown || !errors.Is(serverErr, secure.ErrRefused) || len(s.learned) != 1 {
		t.Errorf("no route: %v, %v, %v", o, err, serverErr)
	}
}

// Without the certificate that is expected, the login stays here.
func TestLoginNotSent(t *testing.T) {
	own, peer, ca := testcert.New(t, nil), testcert.New(t, nil), testcert.New(t, nil, testcert.Authority())
	good := fingerprints(own, peer)
	good.s.Peers, good.s.Login = nil, func(context.Context, secure.LoginRequest) bool { t.Error("asked"); return true }
	other := good
	other.c.Fingerprints = []secure.Fingerprint{own.Fingerprint()}
	roots := good
	roots.c.Fingerprints, roots.c.Roots = nil, ca.Pool()
	long := strings.Repeat("x", 255)
	for name, c := range map[string]struct {
		w     sides
		login secure.Login
		want  error
	}{
		"another certificate": {other, user, secure.ErrUntrusted},
		"a CA":                {roots, user, secure.ErrConfig},
		"no user":             {good, secure.NewLogin("", "x"), secure.ErrConfig},
		"long user":           {good, secure.NewLogin(long, ""), secure.ErrConfig},
		"long password":       {good, secure.NewLogin("a", long), secure.ErrConfig},
		"a zero":              {good, secure.NewLogin("a", "b\x00c"), secure.ErrConfig},
	} {
		client, err := NewClient(c.w.c, "x")
		if err != nil {
			t.Fatal(err)
		}
		server, err := NewServer(c.w.s)
		if err != nil {
			t.Fatal(err)
		}
		if _, o, _, err := login(t, client, server, c.login); o != NotSent || !errors.Is(err, c.want) {
			t.Errorf("%s: %v, %v", name, o, err)
		}
	}
	// The connection breaks before the login.
	client, err := NewClient(good.c, "x")
	if err != nil {
		t.Fatal(err)
	}
	a, b := tcp(t)
	raw := &afterTLS{Conn: a, skip: 2}
	go func() {
		s := tls.Server(b, &tls.Config{Certificates: []tls.Certificate{peer.Certificate}, ClientAuth: tls.RequireAnyClientCert, MaxVersion: tls.VersionTLS12, MinVersion: tls.VersionTLS12})
		if s.Handshake() == nil {
			_, _ = io.Copy(io.Discard, s)
		}
	}()
	_, o, err := client.Login(t.Context(), raw, 5*time.Second, plc, user)
	if !errors.Is(err, errBroken) || o != NotSent {
		t.Errorf("%v, %v", o, err)
	}
}

// What the server answers, and what that means for the device.
func TestLoginOutcome(t *testing.T) {
	own, peer := testcert.New(t, nil), testcert.New(t, nil)
	w := fingerprints(own, peer)
	for name, c := range map[string]struct {
		answer []byte
		want   error
		o      Outcome
	}{
		"wrong password": {info{flags: flagResponse, error: 4}.append(nil), secure.RefusedLogin, Refused},
		"no ADS":         {info{flags: flagResponse}.append(nil), secure.ErrRefused, Unknown},
		"nothing":        {nil, io.EOF, Unknown},
		"nonsense":       {make([]byte, 64), secure.ErrMalformed, Unknown},
	} {
		client, err := NewClient(w.c, "")
		if err != nil {
			t.Fatal(err)
		}
		a, b := tcp(t)
		got := make(chan []byte, 1)
		go func() {
			s := tls.Server(b, &tls.Config{Certificates: []tls.Certificate{peer.Certificate}, ClientAuth: tls.RequireAnyClientCert})
			defer func() { _ = s.Close() }()
			b := make([]byte, 64+14+7)
			_, _ = io.ReadFull(s, b)
			got <- b
			_, _ = s.Write(c.answer)
		}()
		_, o, err := client.Login(t.Context(), a, 5*time.Second, plc, user)
		if !errors.Is(err, c.want) || o != c.o {
			t.Errorf("%s: %v, %v", name, o, err)
		}
		// The bytes that AdsLib sends: the flags for a login, and both texts with a zero.
		want := append([]byte{85, 0, 0xF0, 1, 1, 0}, plc[:]...)
		want = append(append(want, 14, 7), make([]byte, 18)...)
		want = append(append(want, "client"...), make([]byte, 26)...)
		want = append(want, "Administrator\x00s3cret\x00"...)
		if b := <-got; !bytes.Equal(b, want) {
			t.Errorf("%s: sent %x, want %x", name, b, want)
		}
	}
}

// Requests with a login that a server does not even ask the application about.
func TestLoginRequests(t *testing.T) {
	own, peer := testcert.New(t, nil), testcert.New(t, nil)
	w := fingerprints(own, peer)
	w.s.Login = func(context.Context, secure.LoginRequest) bool { t.Error("asked"); return true }
	request := func(flags uint16, id ams.NetID, reason uint8) []byte {
		return info{flags: flags, error: reason, netID: id}.appendLogin(nil, user)
	}
	unended := request(flagAddRemote, plc, 0)
	unended[len(unended)-1] = 'x'
	for name, c := range map[string]struct {
		b    []byte
		want error
	}{
		"does not ask for a route": {request(flagForceLogin, plc, 0), secure.RefusedLogin},
		"has no user":              {info{flags: flagAddRemote, netID: plc}.append(nil), secure.RefusedLogin},
		"has no NetID":             {request(flagAddRemote, ams.NetID{}, 0), secure.ErrMalformed},
		"has an error":             {request(flagAddRemote, plc, 1), secure.ErrMalformed},
		"has no end":               {unended, secure.ErrMalformed},
	} {
		s, err := NewServer(w.s)
		if err != nil {
			t.Fatal(err)
		}
		a, b := tcp(t)
		go func() {
			client := tls.Client(a, &tls.Config{Certificates: []tls.Certificate{own.Certificate}, InsecureSkipVerify: true})
			_, _ = client.Write(c.b)
			_, _ = readInfo(client, true, nil)
		}()
		if _, _, err := s.Accept(t.Context(), b, 5*time.Second, may(func(ams.NetID, bool) bool { return true })); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		} else {
			secretIn(t, name, err.Error())
		}
	}
}

func TestLoginFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var f failures
		begin := func(from netip.Addr) bool { _, ok := f.begin(from); return ok }
		one, two := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
		for i := range 5 {
			if !begin(one) {
				t.Errorf("attempt %d", i)
			}
			time.Sleep(time.Second)
		}
		if begin(one) || !begin(two) {
			t.Error("the limit is that of an address")
		}
		time.Sleep(55 * time.Second)
		if !begin(one) || begin(one) {
			t.Error("the first failure is a minute old, and only that")
		}
		// A login that does not fail does not count, but clears nothing: otherwise somebody
		// with a valid one had any number of attempts for that of others.
		time.Sleep(time.Second)
		at, ok := f.begin(one)
		if !ok {
			t.Error("the second failure is a minute old")
		}
		f.forget(one, at)
		if !begin(one) || begin(one) {
			t.Error("the place of the good one is free, and only that")
		}
		at, _ = f.begin(netip.IPv4Unspecified())
		if f.forget(netip.IPv4Unspecified(), at); len(f.last) != 2 {
			t.Errorf("%d addresses", len(f.last))
		}
		for i := range maxFailing {
			f.begin(netip.AddrFrom4([4]byte{10, 0, byte(i >> 8), byte(i)}))
		}
		if len(f.last) != maxFailing || !begin(netip.MustParseAddr("192.0.2.3")) || len(f.last) != maxFailing {
			t.Errorf("%d addresses", len(f.last))
		}
		time.Sleep(time.Minute)
		if !begin(netip.MustParseAddr("192.0.2.4")) || len(f.last) != 1 {
			t.Errorf("%d addresses", len(f.last))
		}
	})
	// The server does not ask when there were too many.
	s := &Server{login: func(context.Context, secure.LoginRequest) bool { return false }, logins: make(chan struct{}, MaxLogins)}
	for i := range 6 {
		err := s.enter(t.Context(), info{flags: flagAddRemote, netID: plc}, user, secure.Fingerprint{}, &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1)})
		if !errors.Is(err, secure.RefusedLogin) || strings.Contains(err.Error(), "too many") != (i == 5) {
			t.Errorf("attempt %d: %v", i, err)
		}
	}
}

// The certificates that logins add for a NetID are limited: the one used longest ago goes.
func TestLearnedCertificates(t *testing.T) {
	s := &Server{learned: map[ams.NetID][]secure.Fingerprint{}}
	id := ams.NetID{1, 2, 3, 4, 1, 1}
	for i := range MaxLearned + 3 {
		s.trust(id, secure.Fingerprint{byte(i + 1)})
	}
	s.trust(id, secure.Fingerprint{5}) // used again: it is the newest now
	l := s.learned[id]
	if len(l) != MaxLearned || l[0] != (secure.Fingerprint{5}) || l[1] != (secure.Fingerprint{MaxLearned + 3}) || l[MaxLearned-1] != (secure.Fingerprint{4}) {
		t.Error(l)
	}
	s.trust(ams.NetID{9}, secure.Fingerprint{1})
	if s.Forget(id); len(s.learned) != 1 {
		t.Error(s.learned)
	}
}

// The limit is that of a source: an IPv4 address, in whatever form, or an IPv6 network.
func TestLoginFailuresOfNetworks(t *testing.T) {
	for want, addresses := range map[int][]string{
		5:  {"2001:db8::%x", "2001:db8:0:0:%x::1", "::ffff:192.0.2.7", "192.0.2.7"},
		10: {"2001:db8:0:%x::1", "192.0.2.%d"},
	} {
		for _, form := range addresses {
			calls := 0
			s := &Server{login: func(context.Context, secure.LoginRequest) bool { calls++; return false }, logins: make(chan struct{}, MaxLogins)}
			for i := range 10 {
				at := form
				if strings.Contains(form, "%") {
					at = fmt.Sprintf(form, i+1)
				}
				_ = s.enter(t.Context(), info{flags: flagAddRemote, netID: plc}, user, secure.Fingerprint{}, net.TCPAddrFromAddrPort(netip.AddrPortFrom(netip.MustParseAddr(at), 5000)))
			}
			if calls != want {
				t.Errorf("10 logins from %s: the function was called %d times, want %d", form, calls, want)
			}
		}
	}
}

// However many sources fail, another one can log in, one that has too many failures stays
// refused, and no more sources are remembered. Only as many sources with too many failures
// push out one of them.
func TestLoginFailuresOfManySources(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var f failures
		begin := func(from netip.Addr) bool { _, ok := f.begin(from); return ok }
		many := func(net byte, i int) netip.Addr { return netip.AddrFrom4([4]byte{10, net, byte(i >> 8), byte(i)}) }
		limited := netip.MustParseAddr("192.0.2.1")
		for range maxFailures {
			begin(limited)
		}
		time.Sleep(time.Second)
		for i := range 3 * maxFailing {
			if !begin(many(1, i)) {
				t.Fatalf("source %d is refused", i)
			}
			if len(f.last) > maxFailing {
				t.Fatalf("%d sources", len(f.last))
			}
		}
		if begin(limited) {
			t.Error("many sources reset the count of one that has too many")
		}
		if !begin(netip.MustParseAddr("192.0.2.3")) || !begin(netip.MustParseAddr("192.0.2.4")) {
			t.Error("another source is refused")
		}
		time.Sleep(time.Second)
		for i := range maxFailing {
			for range maxFailures {
				begin(many(2, i))
			}
		}
		if len(f.last) != maxFailing || !begin(limited) {
			t.Errorf("%d sources, and the first one of as many with too many failures is still refused", len(f.last))
		}
	})
}

// The login function is not called by a server that has closed, and one that panics refuses.
func TestLoginFunctionIsolated(t *testing.T) {
	calls, panics := 0, 0
	s := &Server{logins: make(chan struct{}, MaxLogins), login: func(context.Context, secure.LoginRequest) bool { calls++; panic("login") }}
	s.Go, s.Panicked = func(func()) bool { return false }, func() { panics++ }
	if why := s.ask(t.Context(), secure.LoginRequest{}); why != "the server closed" || calls != 0 || len(s.logins) != 0 {
		t.Error(why, calls)
	}
	s.Go = nil
	if why := s.ask(t.Context(), secure.LoginRequest{}); why != "the application refused it" || calls != 1 || panics != 1 || len(s.logins) != 0 {
		t.Error(why, calls, panics)
	}
	s.login = func(context.Context, secure.LoginRequest) bool { runtime.Goexit(); return true }
	if why := s.ask(t.Context(), secure.LoginRequest{}); why != "the application refused it" || panics != 2 || len(s.logins) != 0 {
		t.Error("the end of its goroutine:", why, panics)
	}
	s.Panicked = nil
	if why := s.ask(t.Context(), secure.LoginRequest{}); why != "the application refused it" {
		t.Error(why)
	}
}
