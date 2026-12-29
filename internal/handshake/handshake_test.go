// SPDX-License-Identifier: MIT

package handshake

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
)

var plc = ams.NetID{192, 0, 2, 20, 1, 1} // the client

// sides are the settings of both, which a case changes.
type sides struct {
	c     secure.Client
	s     secure.Server
	route bool
}

func fingerprints(client, server *testcert.Cert) sides {
	return sides{
		secure.Client{Certificate: client.Certificate, Fingerprints: []secure.Fingerprint{server.Fingerprint()}, Hostname: "client"},
		secure.Server{Certificate: server.Certificate, NetID: router, Hostname: "server", Peers: []secure.Peer{{NetID: plc, Fingerprints: []secure.Fingerprint{client.Fingerprint()}}}}, true,
	}
}

func shared(ca, client, server *testcert.Cert) sides {
	return sides{
		secure.Client{Certificate: client.Certificate, Roots: ca.Pool(), Hostname: "client"},
		secure.Server{Certificate: server.Certificate, NetID: router, Roots: ca.Pool(), Peers: []secure.Peer{{NetID: plc, Name: "client"}}}, true,
	}
}

type end struct {
	conn  *Conn
	about secure.Connection
	err   error
}

func tcp(t *testing.T) (client, server net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	if client, err = net.Dial("tcp", ln.Addr().String()); err != nil {
		t.Fatal(err)
	}
	if server, err = ln.Accept(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = client.Close(), server.Close() })
	return client, server
}

// meet connects both. newest is the newest version of TLS that the server takes.
func meet(t *testing.T, w sides, newest uint16) (client, server end) {
	t.Helper()
	c, err := NewClient(w.c, "plc.example")
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(w.s)
	if err != nil {
		t.Fatal(err)
	}
	s.tls.MaxVersion = newest
	a, b := tcp(t)
	done := make(chan end)
	go func() {
		conn, about, err := s.Accept(t.Context(), b, 5*time.Second, may(func(id ams.NetID, _ bool) bool { return w.route && id == plc }))
		done <- end{conn, about, err}
	}()
	conn, about, err := c.Connect(t.Context(), a, 5*time.Second, plc)
	return end{conn, about, err}, <-done
}

func TestConnect(t *testing.T) {
	ca := testcert.New(t, nil, testcert.Authority())
	middle := testcert.New(t, ca, testcert.Authority())
	server := []testcert.Option{testcert.DNS("plc.example")}
	legacy := func(w sides) sides { w.c.AllowLegacyCommonName, w.s.AllowLegacyCommonName = true, true; return w }
	other := testcert.New(t, nil).Fingerprint()
	for name, w := range map[string]sides{
		"fingerprints":      fingerprints(testcert.New(t, nil), testcert.New(t, nil)),
		"RSA":               fingerprints(testcert.NewRSA(t, nil), testcert.NewRSA(t, nil)),
		"shared CA":         shared(ca, testcert.New(t, ca, testcert.DNS("client")), testcert.New(t, ca, server...)),
		"a CA between":      shared(ca, testcert.New(t, middle, testcert.DNS("client")), testcert.New(t, middle, server...)),
		"with their usages": shared(ca, testcert.New(t, ca, testcert.DNS("client"), testcert.Usage(x509.ExtKeyUsageClientAuth)), testcert.New(t, ca, testcert.DNS("plc.example"), testcert.Usage(x509.ExtKeyUsageServerAuth))),
		"common names":      legacy(shared(ca, testcert.New(t, ca, testcert.CommonName("client")), testcert.New(t, ca, testcert.CommonName("PLC.example")))),
		"another name": func() sides {
			w := shared(ca, testcert.New(t, ca, testcert.DNS("client")), testcert.New(t, ca, testcert.IP("192.0.2.10")))
			w.c.Name = "192.0.2.10"
			return w
		}(),
		"common name, an address": func() sides {
			w := legacy(shared(ca, testcert.New(t, ca, testcert.CommonName("client")), testcert.New(t, ca, testcert.CommonName("192.0.2.10"))))
			w.c.Name = "192.0.2.10"
			return w
		}(),
		"one of several fingerprints": func() sides {
			w := fingerprints(testcert.New(t, nil), testcert.New(t, nil))
			w.c.Fingerprints = append([]secure.Fingerprint{other}, w.c.Fingerprints...)
			w.s.Peers[0].Fingerprints = append([]secure.Fingerprint{other}, w.s.Peers[0].Fingerprints...)
			return w
		}(),
	} {
		for _, version := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
			t.Run(name+" "+tls.VersionName(version), func(t *testing.T) {
				w := w
				w.c.TLS13Only = version == tls.VersionTLS13
				c, s := meet(t, w, version)
				if c.err != nil || s.err != nil {
					t.Fatalf("client: %v, server: %v", c.err, s.err)
				}
				if c.about.Router != router || s.about.Router != plc || c.about.Version != version || c.about.CipherSuite == 0 || s.about.Hostname != "client" ||
					c.about.Fingerprint != secure.FingerprintOf(leaf(t, w.s.Certificate)) || s.about.Fingerprint != secure.FingerprintOf(leaf(t, w.c.Certificate)) {
					t.Errorf("%+v, %+v", c.about, s.about)
				}
				if _, err := c.conn.Write([]byte("frame")); err != nil {
					t.Fatal(err)
				}
				b := make([]byte, 5)
				if _, err := io.ReadFull(s.conn, b); err != nil || string(b) != "frame" {
					t.Errorf("%q, %v", b, err)
				}
				if err := errors.Join(c.conn.Close(), s.conn.Close()); err != nil {
					t.Error(err)
				}
			})
		}
	}
}

func leaf(t *testing.T, c tls.Certificate) *x509.Certificate {
	t.Helper()
	l, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// Whoever is not trusted gets no connection, on either side.
func TestConnectRefuses(t *testing.T) {
	ca, otherCA := testcert.New(t, nil, testcert.Authority()), testcert.New(t, nil, testcert.Authority())
	client, server := testcert.New(t, ca, testcert.DNS("client")), testcert.New(t, ca, testcert.DNS("plc.example"))
	pins := func(fn func(w *sides)) sides {
		w := fingerprints(testcert.New(t, nil), testcert.New(t, nil))
		fn(&w)
		return w
	}
	legacy := func(w sides) sides { w.c.AllowLegacyCommonName, w.s.AllowLegacyCommonName = true, true; return w }
	expired, later := testcert.Valid(-2*time.Hour, -time.Hour), testcert.Valid(time.Hour, 2*time.Hour)
	for name, c := range map[string]struct {
		sides
		client, server error
	}{
		"fingerprint of the server": {pins(func(w *sides) { w.c.Fingerprints[0][0]++ }), secure.ErrUntrusted, nil},
		"fingerprint of the client": {pins(func(w *sides) { w.s.Peers[0].Fingerprints[0][0]++ }), secure.ErrRefused, secure.ErrUntrusted},
		"fingerprint of a CA above": {func() sides {
			w := fingerprints(client, server)
			w.c.Fingerprints[0] = ca.Fingerprint()
			return w
		}(), secure.ErrUntrusted, nil},
		"server expired, pinned": {fingerprints(testcert.New(t, nil), testcert.New(t, nil, expired)), secure.ErrUntrusted, nil},
		"client expired, pinned": {fingerprints(testcert.New(t, nil, expired), testcert.New(t, nil)), secure.ErrRefused, secure.ErrUntrusted},
		"server not valid yet":   {fingerprints(testcert.New(t, nil), testcert.New(t, nil, later)), secure.ErrUntrusted, nil},
		"certificate of another peer": {pins(func(w *sides) {
			w.s.Peers = append(w.s.Peers, secure.Peer{NetID: router, Fingerprints: w.s.Peers[0].Fingerprints})
			w.s.Peers[0].Fingerprints = []secure.Fingerprint{ca.Fingerprint()}
		}), secure.RefusedCertificate, secure.RefusedCertificate},
		"Net ID is no peer":            {pins(func(w *sides) { w.s.Peers[0].NetID = router }), secure.RefusedCertificate, secure.RefusedCertificate},
		"no route":                     {pins(func(w *sides) { w.route = false }), secure.ErrRefused, secure.ErrRefused},
		"server of another CA":         {shared(ca, client, testcert.New(t, otherCA, testcert.DNS("plc.example"))), secure.ErrUntrusted, nil},
		"client of another CA":         {shared(ca, testcert.New(t, otherCA, testcert.DNS("client")), server), secure.ErrRefused, secure.ErrUntrusted},
		"server expired":               {shared(ca, client, testcert.New(t, ca, testcert.DNS("plc.example"), expired)), secure.ErrUntrusted, nil},
		"server not for a server":      {shared(ca, client, testcert.New(t, ca, testcert.DNS("plc.example"), testcert.Usage(x509.ExtKeyUsageClientAuth))), secure.ErrUntrusted, nil},
		"client not for a client":      {shared(ca, testcert.New(t, ca, testcert.DNS("client"), testcert.Usage(x509.ExtKeyUsageServerAuth)), server), secure.ErrRefused, secure.ErrUntrusted},
		"name of the server":           {shared(ca, client, testcert.New(t, ca, testcert.DNS("other.example"))), secure.ErrUntrusted, nil},
		"name of the client":           {shared(ca, testcert.New(t, ca, testcert.DNS("other")), server), secure.RefusedName, secure.RefusedName},
		"common name without the flag": {shared(ca, client, testcert.New(t, ca, testcert.CommonName("plc.example"))), secure.ErrUntrusted, nil},
		"common name next to another":  {legacy(shared(ca, client, testcert.New(t, ca, testcert.CommonName("plc.example"), testcert.DNS("other.example")))), secure.ErrUntrusted, nil},
		"common name next to an IP":    {legacy(shared(ca, client, testcert.New(t, ca, testcert.CommonName("plc.example"), testcert.IP("192.0.2.1")))), secure.ErrUntrusted, nil},
		"other common name":            {legacy(shared(ca, client, testcert.New(t, ca, testcert.CommonName("other.example")))), secure.ErrUntrusted, nil},
	} {
		for _, version := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
			t.Run(name+" "+tls.VersionName(version), func(t *testing.T) {
				a, b := meet(t, c.sides, version)
				if !errors.Is(a.err, c.client) || a.conn != nil || b.err == nil || b.conn != nil || c.server != nil && !errors.Is(b.err, c.server) {
					t.Errorf("client: %v, server: %v", a.err, b.err)
				}
			})
		}
	}
}

// Neither side takes TLS 1.2 when it is told to.
func TestTLS13Only(t *testing.T) {
	w := fingerprints(testcert.New(t, nil), testcert.New(t, nil))
	w.c.TLS13Only = true
	if c, s := meet(t, w, tls.VersionTLS12); !errors.Is(c.err, secure.ErrNoCommonTLS) || s.err == nil {
		t.Errorf("client: %v, server: %v", c.err, s.err)
	}
	w.s.TLS13Only = true
	server, err := NewServer(w.s)
	if err != nil {
		t.Fatal(err)
	}
	a, b := tcp(t)
	go func() {
		_ = tls.Client(a, &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12}).HandshakeContext(t.Context())
	}()
	if _, _, err := server.Accept(t.Context(), b, 5*time.Second, Asked{}); err == nil {
		t.Error("the server took TLS 1.2")
	}
}

func TestSettingsRefused(t *testing.T) {
	own := testcert.New(t, nil)
	pin := []secure.Fingerprint{own.Fingerprint()}
	for name, c := range map[string]secure.Client{
		"nothing":            {},
		"no certificate":     {Fingerprints: pin},
		"no key":             {Fingerprints: pin, Certificate: tls.Certificate{Certificate: own.Certificate.Certificate}},
		"no trust":           {Certificate: own.Certificate},
		"both":               {Certificate: own.Certificate, Fingerprints: pin, Roots: own.Pool()},
		"name without roots": {Certificate: own.Certificate, Fingerprints: pin, Name: "a"},
		"common name, pins":  {Certificate: own.Certificate, Fingerprints: pin, AllowLegacyCommonName: true},
		"host name too long": {Certificate: own.Certificate, Fingerprints: pin, Hostname: strings.Repeat("n", 1024)},
		"host name, a zero":  {Certificate: own.Certificate, Fingerprints: pin, Hostname: "a\x00b"},
		"nothing to compare": {Certificate: own.Certificate, Roots: own.Pool()},
	} {
		if _, err := NewClient(c, ""); !errors.Is(err, secure.ErrConfig) {
			t.Errorf("client, %s: %v", name, err)
		}
	}
	good := secure.Peer{NetID: plc, Fingerprints: pin}
	for name, s := range map[string]secure.Server{
		"no Net ID":           {Certificate: own.Certificate, Peers: []secure.Peer{good}},
		"no peers":            {Certificate: own.Certificate, NetID: router},
		"no certificate":      {NetID: router, Peers: []secure.Peer{good}},
		"peer twice":          {Certificate: own.Certificate, NetID: router, Peers: []secure.Peer{good, good}},
		"peer without Net ID": {Certificate: own.Certificate, NetID: router, Peers: []secure.Peer{{Fingerprints: pin}}},
		"peer without proof":  {Certificate: own.Certificate, NetID: router, Peers: []secure.Peer{{NetID: plc}}},
		"pins and roots":      {Certificate: own.Certificate, NetID: router, Roots: own.Pool(), Peers: []secure.Peer{good}},
		"name without roots":  {Certificate: own.Certificate, NetID: router, Peers: []secure.Peer{{NetID: plc, Name: "a"}}},
		"common name, pins":   {Certificate: own.Certificate, NetID: router, Peers: []secure.Peer{good}, AllowLegacyCommonName: true},
		"login with roots":    {Certificate: own.Certificate, NetID: router, Roots: own.Pool(), Login: func(context.Context, secure.LoginRequest) bool { return true }},
		"host name too long":  {Certificate: own.Certificate, NetID: router, Peers: []secure.Peer{good}, Hostname: strings.Repeat("n", 1024)},
	} {
		if _, err := NewServer(s); !errors.Is(err, secure.ErrConfig) {
			t.Errorf("server, %s: %v", name, err)
		}
	}
}

// What a router can answer after the TLS handshake.
func TestAnswers(t *testing.T) {
	own, peer := testcert.New(t, nil), testcert.New(t, nil)
	w := fingerprints(own, peer)
	answer := func(flags uint16, reason uint8) []byte {
		return info{flags: flags, error: reason, netID: router, name: "router"}.append(nil)
	}
	login := answer(flagResponse|flagAllowed, 0)
	login[0], login[12] = login[0]+2, 2
	for name, c := range map[string]struct {
		answer []byte
		want   error
	}{
		"allowed":            {answer(flagResponse|flagAllowed, 0), nil},
		"in parts":           {answer(flagResponse|flagAllowed, 0), nil},
		"version":            {answer(flagResponse, 1), secure.RefusedVersion},
		"name":               {answer(flagResponse, 2), secure.RefusedName},
		"certificate":        {answer(flagResponse, 3), secure.RefusedCertificate},
		"login":              {answer(flagResponse, 4), secure.RefusedLogin},
		"unknown reason":     {answer(flagResponse|flagAllowed, 77), secure.Refusal(77)},
		"not allowed":        {answer(flagResponse, 0), secure.ErrRefused},
		"no answer":          {answer(flagAllowed, 0), secure.ErrMalformed},
		"with a login":       {append(login, 'u', 0), secure.ErrMalformed},
		"the end":            {nil, io.EOF},
		"the end in between": {answer(flagResponse|flagAllowed, 0)[:40], io.ErrUnexpectedEOF},
	} {
		t.Run(name, func(t *testing.T) {
			client, err := NewClient(w.c, "")
			if err != nil {
				t.Fatal(err)
			}
			a, b := tcp(t)
			go func() {
				s := tls.Server(b, &tls.Config{Certificates: []tls.Certificate{peer.Certificate}, ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS12})
				defer func() { _ = s.Close() }()
				if i, err := readInfo(s, false, nil); err != nil || i.netID != plc || i.name != "client" || i.flags != flagSelfSigned {
					t.Errorf("%+v, %v", i, err)
				}
				step := max(1, len(c.answer))
				if name == "in parts" {
					step = 7
				}
				for rest := c.answer; len(rest) > 0; rest = rest[min(step, len(rest)):] {
					_, _ = s.Write(rest[:min(step, len(rest))])
				}
			}()
			conn, _, err := client.Connect(t.Context(), a, 5*time.Second, plc)
			if !errors.Is(err, c.want) || (err == nil) != (c.want == nil) || (conn == nil) != (err != nil) {
				t.Errorf("%v", err)
			}
		})
	}
}

// What a client can send after the TLS handshake, and what it gets for it.
func TestRequests(t *testing.T) {
	own, peer := testcert.New(t, nil), testcert.New(t, nil)
	w := fingerprints(own, peer)
	request := func(flags uint16, reason uint8) []byte {
		return info{flags: flags, error: reason, netID: plc, name: "client"}.append(nil)
	}
	version := request(0, 0)
	version[4] = 2
	login := request(flagSelfSigned, 0)
	login[0], login[12], login[13] = login[0]+4, 2, 2
	for name, c := range map[string]struct {
		request []byte
		want    error
		answer  int // the reason in it; -1 when there is no answer
	}{
		"known":            {request(flagSelfSigned, 0), nil, 0},
		"version":          {version, secure.RefusedVersion, 1},
		"adds a route":     {request(flagSelfSigned|flagAddRemote, 0), secure.RefusedLogin, 4},
		"checks the login": {request(flagSelfSigned|flagForceLogin, 0), secure.RefusedLogin, 4},
		"has a login":      {append(login, 'u', 0, 'p', 0), secure.RefusedLogin, 4},
		"is an answer":     {request(flagResponse, 0), secure.ErrMalformed, -1},
		"allows itself":    {request(flagAllowed, 0), secure.ErrMalformed, -1},
		"has an error":     {request(0, 1), secure.ErrMalformed, -1},
	} {
		t.Run(name, func(t *testing.T) {
			server, err := NewServer(w.s)
			if err != nil {
				t.Fatal(err)
			}
			a, b := tcp(t)
			type reply struct {
				info
				err error
			}
			got := make(chan reply, 1)
			go func() {
				client := tls.Client(a, &tls.Config{Certificates: []tls.Certificate{own.Certificate}, InsecureSkipVerify: true})
				_, _ = client.Write(c.request)
				i, err := readInfo(client, true, nil)
				got <- reply{i, err}
			}()
			conn, _, err := server.Accept(t.Context(), b, 5*time.Second, may(func(ams.NetID, bool) bool { return true }))
			if !errors.Is(err, c.want) || (err == nil) != (c.want == nil) || (conn == nil) != (err != nil) {
				t.Errorf("%v", err)
			}
			switch r := <-got; {
			case c.answer < 0:
				if r.err == nil {
					t.Errorf("it was answered: %+v", r.info)
				}
			case r.err != nil || int(r.error) != c.answer || (r.flags&flagAllowed != 0) != (c.want == nil) || r.netID != router:
				t.Errorf("%+v, %v", r.info, r.err)
			}
		})
	}
}

// The other side says nothing: the limit and the context both end it.
func TestConnectEnds(t *testing.T) {
	w := fingerprints(testcert.New(t, nil), testcert.New(t, nil))
	client, err := NewClient(w.c, "")
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(w.s)
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	for name, c := range map[string]struct {
		ctx   context.Context
		limit time.Duration
		want  error
	}{
		"limit":   {t.Context(), 20 * time.Millisecond, context.DeadlineExceeded},
		"context": {canceled, time.Minute, context.Canceled},
	} {
		a, _ := tcp(t)
		if _, _, err := client.Connect(c.ctx, a, c.limit, plc); !errors.Is(err, c.want) {
			t.Errorf("client, %s: %v", name, err)
		}
		if _, err := a.Write([]byte{0}); !errors.Is(err, net.ErrClosed) {
			t.Errorf("client, %s: the connection is open: %v", name, err)
		}
		_, b := tcp(t)
		if _, _, err := server.Accept(c.ctx, b, c.limit, Asked{}); !errors.Is(err, c.want) {
			t.Errorf("server, %s: %v", name, err)
		}
	}
	// The limit is for the identification too, not for TLS alone.
	a, b := tcp(t)
	go func() {
		_ = tls.Client(a, &tls.Config{Certificates: []tls.Certificate{w.c.Certificate}, InsecureSkipVerify: true}).HandshakeContext(t.Context())
	}()
	if _, _, err := server.Accept(t.Context(), b, 300*time.Millisecond, Asked{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("no identification: %v", err)
	}
}

// A router with only the cipher suites that TwinCAT has by default.
func TestNoCommonTLS(t *testing.T) {
	w := fingerprints(testcert.New(t, nil), testcert.New(t, nil))
	client, err := NewClient(w.c, "")
	if err != nil {
		t.Fatal(err)
	}
	for name, alert := range map[string]byte{"handshake failure": 40, "protocol version": 70, "insufficient security": 71} {
		a, b := tcp(t)
		go func() {
			_, _ = b.Read(make([]byte, 4096))
			_, _ = b.Write([]byte{21, 3, 3, 0, 2, 2, alert})
		}()
		if _, _, err := client.Connect(t.Context(), a, 5*time.Second, plc); !errors.Is(err, secure.ErrNoCommonTLS) {
			t.Errorf("%s: %v", name, err)
		}
	}
	a, b := tcp(t)
	_ = b.Close()
	if _, _, err := client.Connect(t.Context(), a, 5*time.Second, plc); err == nil || errors.Is(err, secure.ErrNoCommonTLS) || errors.Is(err, secure.ErrRefused) {
		t.Errorf("a closed connection: %v", err)
	}
}

// broken is a connection that stops to take bytes.
type broken struct {
	net.Conn
	left int // bytes that it takes; negative for all
}

var errBroken = errors.New("broken")

func (b *broken) Write(p []byte) (int, error) {
	if b.left < 0 {
		return b.Conn.Write(p)
	}
	n := min(b.left, len(p))
	b.left -= n
	if n < len(p) {
		_, _ = b.Conn.Write(p[:n])
		return n, errBroken
	}
	return b.Conn.Write(p)
}

// Write says 0 only when nothing left, whatever crypto/tls says.
func TestWriteOutcome(t *testing.T) {
	w := fingerprints(testcert.New(t, nil), testcert.New(t, nil))
	client, err := NewClient(w.c, "")
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(w.s)
	if err != nil {
		t.Fatal(err)
	}
	for _, left := range []int{0, 1, 5, 40} {
		a, b := tcp(t)
		go func() {
			if c, _, err := server.Accept(t.Context(), b, 5*time.Second, may(func(ams.NetID, bool) bool { return true })); err == nil {
				_, _ = io.Copy(io.Discard, c)
			}
		}()
		cut := &broken{a, -1}
		conn, _, err := client.Connect(t.Context(), cut, 5*time.Second, plc)
		if err != nil {
			t.Fatal(err)
		}
		cut.left = left
		if n, err := conn.Write(make([]byte, 100)); !errors.Is(err, errBroken) || (n > 0) != (left > 0) {
			t.Errorf("%d bytes left: %d, %v", left, n, err)
		}
	}
	// Neither the identification nor its answer can be sent. The handshake of TLS 1.3
	// has other sizes each time, so the write after it is the one that fails.
	for _, side := range []string{"client", "server"} {
		a, b := tcp(t)
		ends := map[string]net.Conn{"client": a, "server": b}
		ends[side] = &afterTLS{Conn: ends[side], skip: map[string]int{"client": 2, "server": 1}[side]}
		failed := make(chan error, 1)
		go func() {
			_, _, err := server.Accept(t.Context(), ends["server"], 5*time.Second, may(func(ams.NetID, bool) bool { return true }))
			failed <- err
		}()
		_, _, err := client.Connect(t.Context(), ends["client"], 5*time.Second, plc)
		if other := <-failed; side == "server" {
			err = other
		}
		if !errors.Is(err, errBroken) {
			t.Errorf("%s: %v", side, err)
		}
	}
}

// afterTLS fails after skip writes, which are those of the handshake.
type afterTLS struct {
	net.Conn
	skip int
}

func (c *afterTLS) Write(p []byte) (int, error) {
	if c.skip--; c.skip < 0 {
		return 0, errBroken
	}
	return c.Conn.Write(p)
}

func TestVerifyNoCertificate(t *testing.T) {
	c, err := settings(testcert.New(t, nil).Certificate, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.VerifyConnection(tls.ConnectionState{}); !errors.Is(err, secure.ErrUntrusted) {
		t.Error(err)
	}
}

// A refusal that the other side is told is given to Refusing first: the other side has
// no answer while Refusing runs. One that is not refused, and one that fails without an
// answer, is none for Refusing.
func TestRefusingComesFirst(t *testing.T) {
	stranger := ams.NetID{192, 0, 2, 99, 1, 1}
	for name, x := range map[string]struct {
		route bool
		as    ams.NetID
		want  error
	}{
		"no route":        {false, plc, secure.ErrRefused},
		"no peer with it": {true, stranger, secure.RefusedCertificate},
		"accepted":        {true, plc, nil},
	} {
		t.Run(name, func(t *testing.T) {
			peer := testcert.New(t, nil)
			w := fingerprints(peer, testcert.New(t, nil))
			c, err := NewClient(w.c, "plc.example")
			if err != nil {
				t.Fatal(err)
			}
			s, err := NewServer(w.s)
			if err != nil {
				t.Fatal(err)
			}
			a, b := tcp(t)
			refusing, release, answered := make(chan error, 1), make(chan struct{}), make(chan error, 1)
			asked := may(func(ams.NetID, bool) bool { return x.route })
			asked.Refusing = func(about secure.Connection, err error) {
				if about.Router != x.as || about.Fingerprint != peer.Fingerprint() {
					t.Errorf("%+v", about)
				}
				refusing <- err
				<-release
			}
			go func() {
				_, _, err := c.Connect(t.Context(), a, 5*time.Second, x.as)
				answered <- err
			}()
			done := make(chan error, 1)
			go func() {
				_, _, err := s.Accept(t.Context(), b, 5*time.Second, asked)
				done <- err
			}()
			if x.want == nil {
				if err, served := <-answered, <-done; err != nil || served != nil || len(refusing) != 0 {
					t.Errorf("%v, %v, %d refusals", err, served, len(refusing))
				}
				return
			}
			select {
			case err := <-refusing:
				if !errors.Is(err, x.want) {
					t.Errorf("refusing: %v", err)
				}
			case err := <-done:
				t.Fatalf("refused without telling: %v", err)
			}
			select {
			case err := <-answered:
				t.Errorf("the other side has its answer before the refusal is told here: %v", err)
			case <-time.After(50 * time.Millisecond):
			}
			close(release)
			if err, served := <-answered, <-done; !errors.Is(err, x.want) || !errors.Is(served, x.want) {
				t.Errorf("%v, %v", err, served)
			}
		})
	}
	// TLS that fails has no answer, and is no refusal to tell of.
	s, err := NewServer(fingerprints(testcert.New(t, nil), testcert.New(t, nil)).s)
	if err != nil {
		t.Fatal(err)
	}
	a, b := tcp(t)
	_ = a.Close()
	if _, _, err := s.Accept(t.Context(), b, 5*time.Second, Asked{Refusing: func(secure.Connection, error) { t.Error("refusing") }}); err == nil {
		t.Error("accepted")
	}
}
