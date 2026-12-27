// SPDX-License-Identifier: MIT

//go:build captures

package client_test

import (
	"os"
	"testing"

	"github.com/otfabric/go-ads/internal/capture"
)

// TestCaptureClientExtended replays the captures that are not in the
// repository; see "make captures-extended".
func TestCaptureClientExtended(t *testing.T) {
	dir := os.Getenv("ADS_CAPTURES")
	m, err := capture.LoadExtended(captures, dir)
	if err != nil {
		t.Fatal(err)
	}
	checkClient(t, dir, m, replayed{requests: 409, answers: 406, cancelled: 3, unknown: 53, samples: 12, malformed: 2})
}
