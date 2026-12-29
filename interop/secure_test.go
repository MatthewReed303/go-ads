//go:build interop

// SPDX-License-Identifier: MIT

package interop

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
)

// testTarget has package client connect to the target that Beckhoff wrote for the
// tests of AdsLib. It has the state only, and takes any certificate: it shows that
// the handshake and the identification are understood, not that a client is refused.
func testTarget(t *testing.T, net lan) {
	local := ams.Addr{NetID: ams.NetID{192, 0, 2, 40, 1, 1}, Port: 33000}
	target := ams.NetID{10, 20, 30, 40, 1, 1}
	for i, c := range []struct {
		name    string
		args    []string
		version uint16
		change  bool
		want    error
	}{
		{"TLS 1.2", nil, tls.VersionTLS12, false, nil},
		{"TLS 1.3", []string{"--tls-version", "1.3"}, tls.VersionTLS13, false, nil},
		{"another fingerprint", nil, 0, true, secure.ErrUntrusted},
		{"version refused", []string{"--error", "1"}, 0, false, secure.RefusedVersion},
		{"name refused", []string{"--error", "2"}, 0, false, secure.RefusedName},
		{"certificate refused", []string{"--error", "3"}, 0, false, secure.RefusedCertificate},
		{"login refused", []string{"--error", "4"}, 0, false, secure.RefusedLogin},
		{"not allowed", []string{"--ams-allowed", "0"}, 0, false, secure.ErrRefused},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			id := container(t, append([]string{"--network", net.name, "--ip", fmt.Sprint(net.subnet, 200+i), "-p", "127.0.0.1::8016", image(clientOf(t, "adslib")), "tls-target"}, c.args...)...)
			var ready struct{ Fingerprint string }
			eventually(t, "the target is ready", func() bool { return json.Unmarshal([]byte(docker(t, "logs", id)), &ready) == nil })
			f, err := secure.ParseFingerprint(ready.Fingerprint)
			if err != nil {
				t.Fatal(err)
			}
			if c.change {
				f[0]++
			}
			k, err := client.Dial(t.Context(), net.address(t, id), client.WithLocalAddr(local),
				client.WithTLS(secure.Client{Certificate: net.tls.client.Certificate, Fingerprints: []secure.Fingerprint{f}}))
			if !errors.Is(err, c.want) || (err == nil) != (c.want == nil) {
				t.Fatalf("%v, want %v", err, c.want)
			}
			if err == nil {
				if s, err := k.Device(ams.Addr{NetID: target, Port: 851}).State(t.Context()); err != nil || s.ADS != adscodec.StateRun {
					t.Error(s, err)
				}
				if about, ok := k.Secure(); !ok || about.Version != c.version || about.Router != target || about.Hostname != "fake-target" {
					t.Errorf("%+v, %t", about, ok)
				}
				_ = k.Close()
			}
			// What the target saw. A client that does not trust it says nothing.
			var seen struct {
				ClientCertificate, Identified bool
				NetID, Source                 string
				Flags                         int
				Requests                      int
			}
			eventually(t, "the target tells about the connection", func() bool {
				lines := strings.Split(docker(t, "logs", id), "\n")
				return len(lines) > 1 && json.Unmarshal([]byte(lines[1]), &seen) == nil
			})
			if seen.Identified == c.change || !c.change && (!seen.ClientCertificate || seen.NetID != local.NetID.String() || seen.Flags != 0x10) {
				t.Errorf("the target saw %+v", seen)
			}
			requests := 0
			if c.want == nil {
				requests = 1
				if seen.Source != local.NetID.String() {
					t.Errorf("the request came from %q, not from %s", seen.Source, local.NetID)
				}
			}
			if seen.Requests != requests {
				t.Errorf("the target saw %d requests, want %d", seen.Requests, requests)
			}
		})
	}
}

// testRefusals has each side meet the .NET router with the wrong certificate. None
// may get an answer, and nothing may go back to plain ADS.
func testRefusals(t *testing.T, net lan) {
	good, other := newIdentities(t, net.subnet, false), newIdentities(t, net.subnet, false)
	target := ams.NetID{192, 0, 2, 10, 1, 1}
	local := ams.Addr{NetID: ams.NetID{192, 0, 2, 41, 1, 1}, Port: 33000}
	t.Run("client", func(t *testing.T) {
		net := net
		net.tls = good
		id := net.serve(t, net.subnet+"210", "beckhoff-dotnet", "--route", local.NetID.String()+"="+net.subnet+"1")
		expired := testcert.NewRSA(t, good.ca, testcert.DNS("client"), testcert.Valid(-2*time.Hour, -time.Hour))
		for name, c := range map[string]struct {
			s    secure.Client
			ours bool // package client is the one that refuses
		}{
			"server of another CA":     {secure.Client{Certificate: good.client.Certificate, Roots: other.ca.Pool()}, true},
			"server with another name": {secure.Client{Certificate: good.client.Certificate, Roots: good.ca.Pool(), Name: "plc.example"}, true},
			"another fingerprint":      {secure.Client{Certificate: good.client.Certificate, Fingerprints: []secure.Fingerprint{good.client.Fingerprint()}}, true},
			"client of another CA":     {secure.Client{Certificate: other.client.Certificate, Roots: good.ca.Pool()}, false},
			"client expired":           {secure.Client{Certificate: expired.Certificate, Roots: good.ca.Pool()}, false},
		} {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			c1, err := client.Dial(ctx, net.address(t, id), client.WithLocalAddr(local), client.WithTLS(c.s))
			cancel()
			if err == nil {
				_ = c1.Close()
			}
			if err == nil || errors.Is(err, secure.ErrUntrusted) != c.ours {
				t.Errorf("%s: %v", name, err)
			}
		}
		// Without TLS there is no answer on this port.
		c, err := client.Dial(t.Context(), net.address(t, id), client.WithLocalAddr(local), client.WithRequestTimeout(3*time.Second))
		if err == nil {
			defer func() { _ = c.Close() }()
			if _, err = c.Device(ams.Addr{NetID: target, Port: 25000}).State(t.Context()); err == nil {
				t.Error("an answer without TLS")
			}
		}
	})
	ca, err := os.ReadFile(filepath.Join(other.dir, "ca.pem"))
	if err == nil {
		err = os.WriteFile(filepath.Join(good.dir, "other-ca.pem"), ca, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Run("server", func(t *testing.T) {
		f, raw := fixture(t, "baseline")
		for i, adapter := range secureClients {
			t.Run(adapter, func(t *testing.T) {
				t.Parallel()
				net := net
				net.tls = good
				host, from, id := fmt.Sprint(net.subnet, 212+i), 214+i, fmt.Sprintf("192.0.2.%d.1.1", 214+i)
				log := container(t, append(append([]string{"--ip", host}, serverArgs(t, net, raw)...), "-route", fmt.Sprintf("%s=%s%d", id, net.subnet, from))...)
				p := newPeer(t, net, adapter, from, id, host, f)
				var a answer
				eventually(t, "a client with the right certificate has an answer", func() bool { a = p.run(t, "state"); return a.OK })
				p.tls = []string{"--tls-cert", "/tls/client.pem", "--tls-ca", "/tls/other-ca.pem"}
				if a := p.run(t, "state"); a.OK {
					t.Errorf("the client trusts a server of another CA")
				}
				p.tls = []string{"--tls-cert", "/tls/server.pem", "--tls-ca", "/tls/ca.pem"} // has another name
				if a := p.run(t, "state"); a.OK || !has(secure.RefusedName.Error())(logged(t, log, has(secure.RefusedName.Error()))) {
					t.Errorf("a client with another name: %v", a)
				}
				p.tls = net.clientFlags()
				p.target[len(p.target)-1] = "192.0.2.250.1.1" // no peer
				if a := p.run(t, "state"); a.OK || !has(secure.RefusedCertificate.Error())(logged(t, log, has(secure.RefusedCertificate.Error()))) {
					t.Errorf("a client with another NetID: %v", a)
				}
			})
		}
	})
}

// testWithout names what is not tested with Secure ADS, because the reference does not
// have it. It fails when one of them gets it: then there is more to test.
func testWithout(t *testing.T) {
	for _, adapter := range references {
		var c, s, target []string
		if about := capabilitiesOf(t, adapter).Secure; about != nil {
			c, s, target = about.Client, about.Server, about.TestTarget
		}
		if (len(c) > 0) != slices.Contains(secureClients, adapter) || (len(s) > 0) != slices.Contains(secureServers, adapter) || (len(target) > 0) != (adapter == "adslib") {
			t.Errorf("%s has Secure ADS as a client %v, a server %v and a target %v", adapter, c, s, target)
		}
		if len(c)+len(s) == 0 {
			t.Logf("not tested: %s has no Secure ADS", adapter)
		}
	}
	t.Log("not tested: sum commands of package client with Secure ADS, as no server has both")
}
