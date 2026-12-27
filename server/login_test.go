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
	"strings"
	"testing"
	"testing/synctest"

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
