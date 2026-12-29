// SPDX-License-Identifier: MIT

package server

import (
	"testing"

	"github.com/otfabric/go-ads/internal/lockcheck"
)

// Every Lock of this package has the deferred Unlock of the same mutex as the next
// statement, so no panic leaves a mutex held: see guard. The test of lockcheck holds
// the other packages to it.
func TestLocksAreReleasedByDefer(t *testing.T) {
	r, err := lockcheck.Read(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, where := range r.Bare {
		t.Error(where)
	}
	// The test still reads the source.
	if r.Locks < 100 || r.Recovers == 0 {
		t.Errorf("%d locks, %d calls of recover", r.Locks, r.Recovers)
	}
}
