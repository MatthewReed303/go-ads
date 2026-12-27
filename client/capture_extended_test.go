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
	checkClient(t, dir, m, replayed{requests: 445, answers: 423, cancelled: 22, unknown: 63, samples: 17, malformed: 2})
}

// TestAoEExtended has the request that TwinCAT sent to an EtherCAT device. The
// client has no such transport: this compares the message behind it.
func TestAoEExtended(t *testing.T) {
	dir := os.Getenv("ADS_CAPTURES")
	m, err := capture.LoadAoE(captures, dir)
	if err != nil {
		t.Fatal(err)
	}
	checkClient(t, dir, m, replayed{requests: 4, answers: 2, cancelled: 2})
}
