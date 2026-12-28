// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"testing"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/leakcheck"
)

const want = `state: Run
Main.level: 41
Main.level after the write: 42
Main.recipe, 300 bytes, more than the 223 of a frame: not sent
Main.recipe, bytes 0 to 149: 150 read
Main.recipe, bytes 150 to 299: 150 read
`

func TestRun(t *testing.T) {
	leakcheck.Check(t)
	device := ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851}
	local := ams.Addr{NetID: ams.NetID{192, 0, 2, 20, 1, 1}, Port: 33000}
	open, stop, err := simulate(t.Context(), device, local.NetID)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(t.Context(), &out, open, device, local); err != nil {
		t.Error(err)
	}
	if err := stop(); err != nil {
		t.Error(err)
	}
	if out.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}
