// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/examples/internal/extest"
	"github.com/otfabric/go-ads/internal/simplc"
)

const want = `Main.level: 0
state: Run
Main.level: 55
state: Stop
Main.level: 57
unsubscribed, 0 samples lost
slow handler, drop oldest: 4 samples handled, 4 of the lost ones seen by the handler, 4 lost in all
slow handler, fail on overflow: ads: notification queue overflow
`

// The test is the PLC program: it changes the value and the state while the example
// watches. Time is that of the bubble, so every cycle is exact.
func TestRun(t *testing.T) {
	extest.Bubble(t, func(t *testing.T, plc *simplc.PLC) {
		var out bytes.Buffer
		done := make(chan error, 1)
		go func() { done <- run(t.Context(), &out, plc.Target(), 3*time.Second) }()

		time.Sleep(time.Second) // the example has the first samples by now, and watches
		if err := plc.Set("Main.level", "INT", 55); err != nil {
			t.Fatal(err)
		}
		time.Sleep(150 * time.Millisecond) // more than a cycle
		plc.Server.SetState(adscodec.DeviceState{ADS: adscodec.StateStop})
		time.Sleep(150 * time.Millisecond)
		// Up and down within one cycle: the device sees no change.
		if err := plc.Set("Main.level", "INT", 56); err != nil {
			t.Fatal(err)
		}
		if err := plc.Set("Main.level", "INT", 55); err != nil {
			t.Fatal(err)
		}
		time.Sleep(150 * time.Millisecond)
		if err := plc.Set("Main.level", "INT", 57); err != nil {
			t.Fatal(err)
		}

		if err := <-done; err != nil {
			t.Fatal(err)
		}
		extest.Equal(t, out.String(), want)
	})
}
