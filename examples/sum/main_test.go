// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"testing"

	"github.com/otfabric/go-ads/examples/internal/extest"
)

const want = `[Main.motor.speed Main.pump.speed Recipe.setpoint]: [1200 0 72.5], 21 requests
Main.level: 0
Main.missing: symbol "Main.missing": ads: no symbol handle: ads: symbol not found (0x710)
Main.counter: 7
Main.level after the write: 12
status: {Motor:1200 Pump:0 Name:line 2}
status: {Motor:1200 Pump:450 Name:line 3}, 9 requests
sum read, 1 request:
  item 0: 0c 00
  item 1: ads: invalid index offset (0x703)
with single requests:
[Main.motor.speed Main.pump.speed Recipe.setpoint]: [1200 450 72.5], 31 requests
Main.level: 12
Main.missing: symbol "Main.missing": ads: no symbol handle: ads: symbol not found (0x710)
Main.counter: 7
Main.level after the write: 12
`

func TestRun(t *testing.T) {
	plc := extest.PLC(t)
	var out bytes.Buffer
	if err := run(t.Context(), &out, plc.Target()); err != nil {
		t.Fatal(err)
	}
	extest.Equal(t, out.String(), want)
}
