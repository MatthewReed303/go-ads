// SPDX-License-Identifier: MIT

package server_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

// settled is the wait of carried for a bubble: nothing takes real time there.
func settled(t *testing.T) func(string, func() bool) {
	return func(what string, ok func() bool) {
		t.Helper()
		synctest.Wait()
		for range 1000 {
			if ok() {
				return
			}
			time.Sleep(time.Millisecond)
			synctest.Wait()
		}
		t.Errorf("waited in vain for %s", what)
	}
}

// What a client and a device do is the same without and with TLS. The modules adsmqtt and
// adsserial run the same table over a broker and over a serial line.
func TestBehaviour(t *testing.T) {
	const frame = 4000
	limits := []server.Option{server.WithLimits(server.Limits{FrameData: frame})}
	fits := client.WithLimits(client.Limits{FrameData: frame})
	check := func(t *testing.T, b *bench, opts ...client.Option) {
		k, err := secured(t, b, append(opts, fits)...)
		if err != nil {
			t.Fatal(err)
		}
		behaviour(t, carried{client: k, device: b.Server, longest: frame - 12, wait: settled(t)})
	}
	t.Run("TCP", func(t *testing.T) {
		run(t, limits, func(t *testing.T, b *bench) { check(t, b) })
	})
	for name, shared := range map[string]bool{"TLS with fingerprints": false, "TLS with a CA": true} {
		t.Run(name, func(t *testing.T) {
			withTLS(t, shared, limits, func(t *testing.T, b *bench, s secure.Client) {
				check(t, b, client.WithTLS(s))
				if k, ok := secureOf(t, b, s); !ok || k.Router != routerID {
					t.Errorf("%+v, %t", k, ok)
				}
			})
		})
	}
}

func secureOf(t *testing.T, b *bench, s secure.Client) (secure.Connection, bool) {
	t.Helper()
	k, err := secured(t, b, client.WithTLS(s))
	if err != nil {
		t.Fatal(err)
	}
	return k.Secure()
}
