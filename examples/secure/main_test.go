// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/examples/internal/extest"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/internal/simplc"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

const want = `router 192.0.2.10.1.1, certificate as expected: true, TLS 1.3
Main.level: 0
`

const wantLogin = `route added at 192.0.2.10.1.1
router 192.0.2.10.1.1, certificate as expected: true, TLS 1.3
Main.level: 0
`

// The program as it runs without flags.
func TestRun(t *testing.T) {
	leakcheck.Check(t)
	plc, cfg, err := simulate()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := plc.Close(); err != nil {
			t.Error(err)
		}
	}()
	var out bytes.Buffer
	if err := run(t.Context(), &out, plc.Target(), cfg); err != nil {
		t.Fatal(err)
	}
	extest.Equal(t, out.String(), want)
}

// A device that knows one client, and takes a new one with the password of a user.
func TestTrust(t *testing.T) {
	device, deviceFP, err := certificate("device")
	if err != nil {
		t.Fatal(err)
	}
	known, knownFP, err := certificate("known")
	if err != nil {
		t.Fatal(err)
	}
	stranger, _, err := certificate("stranger")
	if err != nil {
		t.Fatal(err)
	}
	newcomer := ams.Addr{NetID: ams.NetID{192, 0, 2, 21, 1, 1}, Port: 33000}

	var mu sync.Mutex
	var routes []ams.NetID
	plc := extest.PLC(t,
		server.WithTLS(secure.Server{
			Certificate: device,
			NetID:       simplc.Device.NetID,
			Peers:       []secure.Peer{{NetID: simplc.Local.NetID, Fingerprints: []secure.Fingerprint{knownFP}}},
			// The user may have this NetID and no other.
			Login: func(_ context.Context, r secure.LoginRequest) bool {
				return r.NetID == newcomer.NetID && r.Login.Is("operator", "correct horse")
			},
		}),
		server.WithEvents(func(e server.Event) {
			if e.Kind == server.RouteAdded {
				mu.Lock()
				routes = append(routes, e.Source.NetID)
				mu.Unlock()
			}
		}))
	target := plc.Target()
	var out bytes.Buffer

	// The client that the device knows.
	if err := run(t.Context(), &out, target, config{Certificate: known, Device: deviceFP}); err != nil {
		t.Fatal(err)
	}
	extest.Equal(t, out.String(), want)
	out.Reset()

	// The client expects another certificate than the device has: it does not go on.
	err = run(t.Context(), &out, target, config{Certificate: known, Device: knownFP})
	if !errors.Is(err, secure.ErrUntrusted) {
		t.Error(err)
	}
	// A certificate that the device does not know.
	target.Local = newcomer
	err = run(t.Context(), &out, target, config{Certificate: stranger, Device: deviceFP})
	if !errors.Is(err, secure.ErrRefused) {
		t.Error(err)
	}
	// A wrong password, and the NetID of another client.
	err = run(t.Context(), &out, target, config{Certificate: stranger, Device: deviceFP, Login: secure.NewLogin("operator", "guess")})
	if !errors.Is(err, secure.RefusedLogin) || errors.Is(err, client.ErrOutcomeUnknown) {
		t.Error(err)
	}
	if out.Len() != 0 {
		t.Errorf("printed %q", out.String())
	}

	// The right one adds the route, once. After that the certificate is enough.
	if err := run(t.Context(), &out, target, config{Certificate: stranger, Device: deviceFP, Login: secure.NewLogin("operator", "correct horse")}); err != nil {
		t.Fatal(err)
	}
	extest.Equal(t, out.String(), wantLogin)
	out.Reset()
	if err := run(t.Context(), &out, target, config{Certificate: stranger, Device: deviceFP}); err != nil {
		t.Fatal(err)
	}
	extest.Equal(t, out.String(), want)

	// The events are in after Close.
	if err := plc.Close(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(routes) != 1 || routes[0] != newcomer.NetID {
		t.Errorf("routes added: %v", routes)
	}
}
