// SPDX-License-Identifier: MIT

package adsmqtt_test

import (
	"crypto/tls"
	"testing"

	"github.com/otfabric/go-ads/adsmqtt/internal/testbroker"
)

// broker is the broker of the tests, which the example uses too.
type broker struct{ *testbroker.Broker }

func startBroker(t *testing.T) *broker { return startBrokerTLS(t, nil) }

func startBrokerTLS(t *testing.T, cfg *tls.Config) *broker {
	t.Helper()
	leaks(t) // after the broker and everything else of the test has ended
	b, err := testbroker.Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return &broker{b}
}
