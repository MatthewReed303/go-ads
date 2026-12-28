// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/examples/internal/extest"
	"github.com/otfabric/go-ads/snapshot"
)

const want = `3 variables of simplc, complete: true, changing while they were read: 0
  Recipe.setpoint LREAL, 8 bytes
  Recipe.batch DINT, 4 bytes
  Recipe.product STRING(80), 81 bytes
Recipe.product differs: amber in the file, stout now
Recipe.setpoint differs: 72.5 in the file, 80 now
nothing written: the PLC runs. Stop it, or agree with -running
2 values that are replaced: saved
Recipe.setpoint: written, verified
Recipe.product: written, verified
complete: true
`

// Take, then the PLC changes two values, compare, and restore.
func TestRun(t *testing.T) {
	plc := extest.PLC(t)
	file := filepath.Join(t.TempDir(), "recipe.json")
	var out bytes.Buffer
	do := func(action string, running bool) {
		t.Helper()
		if err := run(t.Context(), &out, plc.Target(), action, file, running); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	do("take", false)

	if err := plc.Set("Recipe.setpoint", "LREAL", 80.0); err != nil {
		t.Fatal(err)
	}
	if err := plc.Set("Recipe.product", "STRING(80)", "stout"); err != nil {
		t.Fatal(err)
	}
	do("compare", false)
	// Refused while the PLC runs, unless the caller agrees.
	if err := run(t.Context(), &out, plc.Target(), "restore", file, false); !errors.Is(err, snapshot.ErrState) {
		t.Fatal(err)
	}

	plc.Server.SetState(adscodec.DeviceState{ADS: adscodec.StateStop})
	do("restore", false)
	do("compare", false) // nothing differs any more
	extest.Equal(t, out.String(), want)

	// The values that the restore replaced are in a file of their own. It has only
	// those: the third variable was not written.
	out.Reset()
	file += ".before"
	do("compare", false)
	extest.Equal(t, out.String(), "Recipe.batch only there: no value in the file, 1001 now\nRecipe.product differs: stout in the file, amber now\nRecipe.setpoint differs: 80 in the file, 72.5 now\n")
}
