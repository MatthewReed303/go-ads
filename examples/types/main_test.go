// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"testing"

	"github.com/otfabric/go-ads/examples/internal/extest"
)

const want = `ST_Motor, 24 bytes
  speed    LREAL                at 0
  bEnabled BOOL                 at 8
  mode     E_Mode               at 10
  temps    ARRAY [0..2] OF REAL at 12
Main.motor: {Speed:1200 Enabled:true Mode:2 Temps:[40 41.5 39]}, mode Auto
Main.motor after the write: map[bEnabled:true mode:1 speed:900 temps:[40 41.5 39]]
Main.pump after two members: {Speed:300 Enabled:false Mode:1 Temps:[20 20 20]}
[Main.motor.speed Main.pump.speed]: [900 300]
a struct that does not fit: symbol "Main.motor": ads: request not sent: Main.motor: ST_Motor.speed: adscodec: the Go type does not fit: float32 for LREAL of 8 bytes
`

func TestRun(t *testing.T) {
	plc := extest.PLC(t)
	var out bytes.Buffer
	if err := run(t.Context(), &out, plc.Target()); err != nil {
		t.Fatal(err)
	}
	extest.Equal(t, out.String(), want)
}
