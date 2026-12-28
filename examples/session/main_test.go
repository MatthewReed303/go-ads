// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"testing"
	"time"

	"github.com/otfabric/go-ads/examples/internal/extest"
	"github.com/otfabric/go-ads/internal/simplc"
)

const want = `Main.level: 0
write 1: done
Main.level: 1
gap: connection lost
write 2: not sent, connection lost
write 3: not sent, connection lost
Main.level: 0
write 4: done
Main.level: 4
write 5: done
Main.level: 5
2 connections, failed attempts: true; subscribed 2 times, 5 samples, 1 gaps, 0 lost
`

// The device goes away after 1.3 s and is back after 3.3 s, as a new device: its
// level is 0 again. Time is that of the bubble.
func TestRun(t *testing.T) {
	extest.Bubble(t, func(t *testing.T, plc *simplc.PLC) {
		var out bytes.Buffer
		done := make(chan error, 1)
		go func() { done <- run(t.Context(), &out, plc.Target(), 5500*time.Millisecond) }()

		time.Sleep(1300 * time.Millisecond)
		if err := plc.Close(); err != nil {
			t.Error(err)
		}
		time.Sleep(2 * time.Second)
		again, err := plc.Restart()
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := again.Close(); err != nil {
				t.Error(err)
			}
		}()

		if err := <-done; err != nil {
			t.Fatal(err)
		}
		extest.Equal(t, out.String(), want)
	})
}
