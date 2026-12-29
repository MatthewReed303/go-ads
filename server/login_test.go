// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

var admin = secure.NewLogin("Administrator", "s3cret")

func TestRegisterSecure(t *testing.T) {
	c, s := trust(t, false)
	s.Peers = nil
	s.Login = func(_ context.Context, r secure.LoginRequest) bool { return r.Login.Is(admin.User(), admin.Password()) }
	elsewhere := server.WithRoute(ams.NetID{192, 0, 2, 21, 1, 1}, netip.MustParseAddr("192.0.2.30"))
	peer := ams.NetID{192, 0, 2, 22, 1, 1} // it has no route
	from := netip.MustParseAddr("192.0.2.22")
	run(t, []server.Option{elsewhere, server.WithTLS(s)}, func(t *testing.T, b *bench) {
		ctx := t.Context()
		var log bytes.Buffer
		opts := []client.Option{client.WithTLS(c), client.WithDialer(b.ln.Dialer("192.0.2.22:5000")), client.WithLogger(slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))}
		if _, err := client.Dial(ctx, "plc", opts...); !errors.Is(err, secure.RefusedCertificate) {
			t.Errorf("before: %v", err)
		}
		_, err := client.RegisterSecure(ctx, "plc", routerID, secure.NewLogin(admin.User(), "s3cret2"), opts...)
		if !errors.Is(err, secure.RefusedLogin) || errors.Is(err, client.ErrOutcomeUnknown) || errors.Is(err, client.ErrNotSent) {
			t.Errorf("wrong password: %v", err)
		}
		if _, err := client.Dial(ctx, "plc", opts...); !errors.Is(err, secure.RefusedCertificate) {
			t.Errorf("after a wrong password: %v", err)
		}
		about, err := client.RegisterSecure(ctx, "plc", routerID, admin, opts...)
		if err != nil || about.Router != routerID || about.Fingerprint != c.Fingerprints[0] {
			t.Fatalf("%+v, %v", about, err)
		}
		k, err := client.Dial(ctx, "plc", opts...)
		if err != nil {
			t.Fatal(err)
		}
		if st, err := k.Device(plc).State(ctx); err != nil || st.ADS != adscodec.StateRun {
			t.Error(st, err)
		}
		_ = k.Close()
		<-k.Done()
		// The route is for the address that it came from.
		if _, err := client.Dial(ctx, "plc", client.WithTLS(c), client.WithDialer(b.ln.Dialer("192.0.2.21:5000")), client.WithLocalAddr(k.LocalAddr())); !errors.Is(err, secure.ErrRefused) {
			t.Errorf("from another address: %v", err)
		}
		// The caller meant another device: it is told where the route is now.
		_, err = client.RegisterSecure(ctx, "plc", ams.NetID{9, 9, 9, 9, 1, 1}, admin, opts...)
		if !errors.Is(err, client.ErrOtherDevice) || !strings.Contains(err.Error(), routerID.String()) {
			t.Errorf("another device: %v", err)
		}
		synctest.Wait()
		b.mu.Lock()
		defer b.mu.Unlock()
		if text := fmt.Sprintf("%s %v %+v %+v %+v", log.String(), err, about, k.Stats(), b.Stats()); log.Len() == 0 || strings.Contains(text, admin.User()) || strings.Contains(text, admin.Password()) {
			t.Errorf("the login: %s", text)
		}
		routes := 0
		for _, e := range b.events {
			if e.Kind == server.RouteAdded {
				if routes++; e.Source.NetID != peer || e.Remote.Addr() != from {
					t.Errorf("%+v", e)
				}
			}
			if text := fmt.Sprintf("%+v", e); strings.Contains(text, admin.User()) || strings.Contains(text, admin.Password()) {
				t.Errorf("an event has the login: %s", text)
			}
		}
		if routes != 1 {
			t.Errorf("%d routes added", routes)
		}
	})
}

func TestRegisterSecureNotSent(t *testing.T) {
	c, s := trust(t, false)
	broken := errors.New("broken")
	dials := client.WithDialer(func(context.Context, string, string) (net.Conn, error) { return nil, broken })
	a, b := net.Pipe()
	defer func() { _ = b.Close() }()
	for name, x := range map[string]struct {
		target ams.NetID
		opts   []client.Option
		want   error
	}{
		"no TLS":          {routerID, nil, secure.ErrConfig},
		"no NetID":        {ams.NetID{}, []client.Option{client.WithTLS(c)}, secure.ErrConfig},
		"no trust":        {routerID, []client.Option{client.WithTLS(secure.Client{Certificate: c.Certificate})}, secure.ErrConfig},
		"a bad option":    {routerID, []client.Option{client.WithTLS(c), client.WithFrameTimeout(-1)}, client.ErrNotSent},
		"no connection":   {routerID, []client.Option{client.WithTLS(c), dials}, broken},
		"no IPv4 address": {routerID, []client.Option{client.WithTLS(c), client.WithDialer(func(context.Context, string, string) (net.Conn, error) { return a, nil })}, client.ErrNotSent},
	} {
		if _, err := client.RegisterSecure(t.Context(), "plc", x.target, admin, x.opts...); !errors.Is(err, x.want) || !errors.Is(err, client.ErrNotSent) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// It is not the router with that fingerprint: it gets no login.
	s.Login = func(context.Context, secure.LoginRequest) bool { t.Error("asked"); return true }
	c.Fingerprints = []secure.Fingerprint{testcert.New(t, nil).Fingerprint()}
	real, err := server.New(plc, server.WithTLS(s))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0") // over a pipe, both would write and wait
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = real.Serve(ln) }()
	if _, err := client.RegisterSecure(t.Context(), ln.Addr().String(), routerID, admin, client.WithTLS(c)); !errors.Is(err, secure.ErrUntrusted) || !errors.Is(err, client.ErrNotSent) {
		t.Error(err)
	}
	_ = real.Close()
	<-real.Done()
	// The answer does not come.
	c2, s2 := trust(t, false)
	s2.Login = func(ctx context.Context, _ secure.LoginRequest) bool { <-ctx.Done(); return false }
	run(t, []server.Option{server.WithTLS(s2)}, func(t *testing.T, b *bench) {
		_, err := client.RegisterSecure(t.Context(), "plc", routerID, admin, client.WithTLS(c2), client.WithDialer(b.ln.Dialer("192.0.2.20:5000")), client.WithFrameTimeout(1e9))
		if !errors.Is(err, client.ErrOutcomeUnknown) || errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
	})
}

// The routes of logins have a limit. When it is reached, a new login takes the place of the
// route that was used longest ago and has no connection: who the application lets in gets in.
func TestLearnedRoutes(t *testing.T) {
	c, s := trust(t, false)
	s.Peers = nil
	s.Login = func(_ context.Context, r secure.LoginRequest) bool { return r.Login.Is(admin.User(), admin.Password()) }
	run(t, []server.Option{server.WithTLS(s)}, func(t *testing.T, b *bench) {
		ctx := t.Context()
		ip := netip.MustParseAddr("192.0.2.40")
		id := func(i int) ams.NetID { return ams.NetID{10, 0, byte(i >> 8), byte(i), 1, 1} }
		opts := []client.Option{client.WithTLS(c), client.WithDialer(b.ln.Dialer("192.0.2.22:5000"))}
		// A peer that logged in first, and is connected.
		if _, err := client.RegisterSecure(ctx, "plc", routerID, admin, opts...); err != nil {
			t.Fatal(err)
		}
		live, err := client.Dial(ctx, "plc", opts...)
		must(t, err)
		defer shut(t, live)
		for i := 1; i < server.MaxLearned; i++ {
			if !b.Learn(id(i), ip, true) {
				t.Fatal(i)
			}
			// One address has 48 places among the events that wait: the function gets
			// those that are there before more are made, so each route has its event.
			if i%32 == 0 {
				synctest.Wait()
			}
		}
		synctest.Wait()
		if !b.Allowed(id(1), ip) || !b.Allowed(id(2), ip) { // used now: the third is the oldest
			t.Fatal("no route")
		}
		// A NetID with routes from two addresses keeps its certificates when one of them goes.
		if !b.Learn(id(4), netip.MustParseAddr("192.0.2.41"), true) || b.Allowed(id(3), ip) {
			t.Error("the oldest one stays")
		}
		// One more: the oldest without a connection goes, and that is not the first one.
		other, _ := trust(t, false)
		other.Fingerprints = c.Fingerprints
		late := []client.Option{client.WithTLS(other), client.WithDialer(b.ln.Dialer("192.0.2.23:5000")), client.WithLocalAddr(ams.Addr{NetID: ams.NetID{192, 0, 2, 23, 1, 1}, Port: 30000})}
		if _, err := client.RegisterSecure(ctx, "plc", routerID, admin, late...); err != nil {
			t.Fatalf("a login that the application accepts: %v", err)
		}
		k, err := client.Dial(ctx, "plc", late...)
		must(t, err)
		defer shut(t, k)
		if _, err := k.Device(plc).State(ctx); err != nil {
			t.Error(err)
		}
		if _, err := live.Device(plc).State(ctx); err != nil {
			t.Errorf("the peer that is connected lost its route: %v", err)
		}
		if b.Allowed(id(4), ip) || !b.Allowed(id(4), netip.MustParseAddr("192.0.2.41")) || !b.Allowed(id(1), ip) || !b.Allowed(id(5), ip) || b.Stats().RoutesForgotten != 2 {
			t.Errorf("%+v", b.Stats())
		}
		// Each route that went has its event, as each one that came has.
		gone := b.of(server.RouteForgotten)
		if len(gone) != 2 || gone[0].Source.NetID != id(3) || gone[0].Remote != netip.AddrPortFrom(ip, 0) || gone[0].Cause != server.CauseRouteLimit || gone[1].Source.NetID != id(4) {
			t.Errorf("%+v", gone)
		}
		added := 0
		for _, e := range b.of(server.RouteAdded) {
			if e.Remote.Addr() == ip {
				added++
			}
		}
		b.mu.Lock()
		for _, e := range b.events {
			if e.Suppressed != 0 || e.Cause == server.CauseEventLimit {
				t.Errorf("an event was left out: %+v", e)
			}
		}
		b.mu.Unlock()
		if added != server.MaxLearned-1 {
			t.Errorf("%d events for the routes from %v, want %d", added, ip, server.MaxLearned-1)
		}
		// Routes whose handshakes still run are not taken, so there can be none to take.
		for i := 0; i < server.MaxLearned; i++ {
			b.Learn(ams.NetID{11, 0, byte(i >> 8), byte(i), 1, 1}, ip, false)
		}
		if b.Learn(ams.NetID{12}, ip, true) || b.Learn(ams.NetID{12}, ip, false) {
			t.Error("no limit")
		}
		limits := 0
		for _, e := range b.of(server.LimitReached) {
			if e.Cause == server.CauseRouteLimit {
				limits++
			}
		}
		if limits != 1 {
			t.Errorf("%d events for the limit of routes", limits)
		}
		// A login that the application accepts and that has no place is refused, and says why.
		third, _ := trust(t, false)
		third.Fingerprints = c.Fingerprints
		_, err = client.RegisterSecure(ctx, "plc", routerID, admin, client.WithTLS(third), client.WithDialer(b.ln.Dialer("192.0.2.24:5000")), client.WithLocalAddr(ams.Addr{NetID: ams.NetID{192, 0, 2, 24, 1, 1}, Port: 30000}))
		refused := b.of(server.ConnectionRefused)
		if !errors.Is(err, secure.ErrRefused) || len(refused) == 0 || refused[len(refused)-1].Cause != server.CauseRouteLimit {
			t.Errorf("%v, %+v", err, refused)
		}
		if !b.Learn(ams.NetID{11, 0, 0, 0, 1, 1}, ip, false) {
			t.Error("a route that is there")
		}
	})
}

// A login function that panics, ends its goroutine or does not return refuses the login. It
// cannot end the server, and it keeps one of eight places, not a handshake of a known peer.
func TestLoginFunctionFails(t *testing.T) {
	c, s := trust(t, false)
	var decision atomic.Pointer[func(ctx context.Context) bool]
	var asked atomic.Int32
	set := func(fn func(ctx context.Context) bool) { decision.Store(&fn) }
	s.Login = func(ctx context.Context, _ secure.LoginRequest) bool { return (*decision.Load())(ctx) }
	var log logged
	run(t, []server.Option{server.WithTLS(s), server.WithLogger(log.logger())}, func(t *testing.T, b *bench) {
		ctx := t.Context()
		attempt := 0
		login := func() error {
			attempt++
			from := fmt.Sprintf("192.0.2.%d:5000", 100+attempt) // an address has five attempts
			other, _ := trust(t, false)
			other.Fingerprints = c.Fingerprints
			_, err := client.RegisterSecure(ctx, "plc", routerID, admin, client.WithTLS(other), client.WithDialer(b.ln.Dialer(from)),
				client.WithLocalAddr(ams.Addr{NetID: ams.NetID{192, 0, 2, byte(100 + attempt), 1, 1}, Port: 30000}), client.WithFrameTimeout(time.Minute))
			return err
		}
		set(func(context.Context) bool { panic("the password is " + admin.Password()) })
		if err := login(); !errors.Is(err, secure.RefusedLogin) {
			t.Errorf("a panic: %v", err)
		}
		set(func(context.Context) bool { runtime.Goexit(); return true })
		if err := login(); !errors.Is(err, secure.RefusedLogin) {
			t.Errorf("the end of the goroutine: %v", err)
		}
		release := make(chan struct{})
		set(func(context.Context) bool { <-release; return true }) // ignores its context, and allows too late
		for i := range 8 {
			start := time.Now()
			if err := login(); !errors.Is(err, secure.RefusedLogin) || time.Since(start) < 5*time.Second || time.Since(start) > 6*time.Second {
				t.Errorf("a login that waits, %d: %v after %v", i, err, time.Since(start))
			}
		}
		set(func(context.Context) bool { asked.Add(1); return true })
		if err := login(); !errors.Is(err, secure.RefusedLogin) || asked.Load() != 0 {
			t.Errorf("no place: %v, asked %d times", err, asked.Load())
		}
		// A peer that is known needs no login, and gets in all the while.
		known, err := secured(t, b, client.WithTLS(c))
		must(t, err)
		if _, err := known.Device(plc).State(ctx); err != nil {
			t.Error(err)
		}
		refused := b.of(server.ConnectionRefused)
		if len(refused) != 11 || b.Stats().Panics != 2 || len(b.of(server.RouteAdded)) != 0 {
			t.Errorf("%d refused, %+v", len(refused), b.Stats())
		}
		for _, e := range refused {
			if e.Cause != server.CauseLogin || e.Secure.Fingerprint == (secure.Fingerprint{}) || e.Secure.Fingerprint == c.Fingerprints[0] || e.Identity != 0 {
				t.Errorf("%+v", e)
			}
		}
		close(release)
		synctest.Wait()
		if err := login(); err != nil || asked.Load() != 1 { // the places are free again
			t.Errorf("after the release: %v, asked %d times", err, asked.Load())
		}
		if n := len(b.of(server.RouteAdded)); n != 1 {
			t.Errorf("%d routes: those that came too late are not added", n)
		}
	})
	records, text := log.records(t)
	if with(records, "ads server: callback panicked", map[string]any{"callback": "login"}) == nil || with(records, "ads server: route added", nil) == nil || strings.Contains(text, admin.Password()) || strings.Contains(text, admin.User()) {
		t.Error(text)
	}
}

// A login that the application accepts makes a route, and the event of the route with it:
// also when the connection of the login ends before the answer to it.
func TestLoginRouteHasEvent(t *testing.T) {
	c, s := trust(t, false)
	s.Peers = nil
	var conn atomic.Pointer[net.Conn]
	s.Login = func(context.Context, secure.LoginRequest) bool {
		_ = (*conn.Load()).Close() // the peer goes while the application decides
		return true
	}
	run(t, []server.Option{server.WithTLS(s)}, func(t *testing.T, b *bench) {
		from := netip.MustParseAddr("192.0.2.40")
		dial := func(ctx context.Context, network, address string) (net.Conn, error) {
			nc, err := b.ln.Dialer(netip.AddrPortFrom(from, 5000).String())(ctx, network, address)
			if err == nil {
				conn.Store(&nc)
			}
			return nc, err
		}
		id := ams.NetID{192, 0, 2, 40, 1, 1}
		opts := []client.Option{client.WithTLS(c), client.WithDialer(dial), client.WithLocalAddr(ams.Addr{NetID: id, Port: 30000})}
		if _, err := client.RegisterSecure(t.Context(), "plc", routerID, admin, opts...); err == nil {
			t.Fatal("a login on a connection that ended")
		}
		synctest.Wait()
		routes, refused := b.of(server.RouteAdded), b.of(server.ConnectionRefused)
		if st := b.Stats(); !b.Allowed(id, from) || st.Accepted != 0 || st.Refused != 1 || len(refused) != 1 {
			t.Fatalf("%+v, %+v", st, refused)
		}
		if len(routes) != 1 || routes[0].Source.NetID != id || routes[0].Remote != netip.AddrPortFrom(from, 0) || routes[0].Secure.Fingerprint != refused[0].Secure.Fingerprint || routes[0].Secure.Fingerprint == (secure.Fingerprint{}) || routes[0].ConnID != refused[0].ConnID {
			t.Errorf("the route is there, and its events are %+v", routes)
		}
		// The peer comes back, and needs no login: the route is not added once more.
		k, err := client.Dial(t.Context(), "plc", client.WithTLS(c), client.WithDialer(b.ln.Dialer("192.0.2.40:5001")), client.WithLocalAddr(ams.Addr{NetID: id, Port: 30000}))
		must(t, err)
		defer shut(t, k)
		if _, err := k.Device(plc).State(t.Context()); err != nil {
			t.Error(err)
		}
		if n := len(b.of(server.RouteAdded)); n != 1 {
			t.Errorf("%d events for one route", n)
		}
	})
}

// A connection that the handshake refuses is counted, and its event made, before the
// other side is told: who sees the refusal finds it in the counters.
func TestHandshakeRefusalIsCountedFirst(t *testing.T) {
	c, s := trust(t, false)
	run(t, []server.Option{server.WithTLS(s), server.WithRoute(clientID, clientIP)}, func(t *testing.T, b *bench) {
		const attempts = 200
		stranger := client.WithLocalAddr(ams.Addr{NetID: ams.NetID{192, 0, 2, 77, 1, 1}, Port: 33000}) // verified, and without a route
		late := 0
		for i := range attempts {
			_, err := client.Dial(t.Context(), "plc", client.WithTLS(c), client.WithDialer(b.ln.Dialer("192.0.2.20:5001")), stranger)
			if !errors.Is(err, secure.ErrRefused) {
				t.Fatal(err)
			}
			if b.Stats().Refused != uint64(i+1) {
				late++
			}
			synctest.Wait()
		}
		st := b.Stats()
		if late != 0 || st.Refused != attempts {
			t.Errorf("%d of %d refusals were not counted when the client had them; %+v", late, attempts, st)
		}
		told := uint64(0)
		for _, e := range b.of(server.ConnectionRefused) {
			if told += 1 + e.Suppressed; e.Cause != server.CauseCertificate || e.Secure.Router != (ams.NetID{192, 0, 2, 77, 1, 1}) {
				t.Errorf("%+v", e)
			}
		}
		if told+st.RefusedUnlisted < attempts || told > attempts {
			t.Errorf("told of %d refusals", told)
		}
	})
}
