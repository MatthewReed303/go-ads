// SPDX-License-Identifier: MIT

// Package extest is what the tests of the examples share.
package extest

import (
	"strings"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/internal/simplc"
	"github.com/otfabric/go-ads/server"
)

// PLC starts the simulated PLC for a test. At the end of the test it is closed, and
// no goroutine of the library may be left. Call it first.
func PLC(t *testing.T, opts ...server.Option) *simplc.PLC {
	t.Helper()
	leakcheck.Check(t)
	plc, err := simplc.Start(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := plc.Close(); err != nil {
			t.Error(err)
		}
	})
	return plc
}

// Bubble runs a test with a PLC in memory, in a testing/synctest bubble: time is not
// real there, so that cycles and waiting times are exact, and a goroutine that is left
// at the end fails the test.
func Bubble(t *testing.T, test func(t *testing.T, plc *simplc.PLC), opts ...server.Option) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		plc, err := simplc.StartInMemory(opts...)
		if err != nil {
			t.Fatal(err)
		}
		test(t, plc)
		if err := plc.Close(); err != nil {
			t.Error(err)
		}
	})
}

// Equal fails the test when the output of an example is not the expected text, and
// shows the first line that differs.
func Equal(t *testing.T, got, want string) {
	t.Helper()
	if got == want {
		return
	}
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := range max(len(g), len(w)) {
		var a, b string
		if i < len(g) {
			a = g[i]
		}
		if i < len(w) {
			b = w[i]
		}
		if a != b {
			t.Errorf("line %d:\n got: %q\nwant: %q\nall of it:\n%s", i+1, a, b, got)
			return
		}
	}
}
