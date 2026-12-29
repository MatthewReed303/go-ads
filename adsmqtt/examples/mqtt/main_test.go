// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adsmqtt"
	"github.com/otfabric/go-ads/adsmqtt/internal/testbroker"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/leakcheck"
)

const want = `station 192.0.2.10.1.1 "simulated device", online: true
state: Run
Main.level: 41
Main.level after the write: 42
`

const wantGone = `station 192.0.2.10.1.1 "simulated device", online: false
station 192.0.2.20.1.1 "go-ads example", online: false
`

var (
	device = ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851}
	local  = ams.NetID{192, 0, 2, 20, 1, 1}
)

// The program with a simulated device, on a broker in this process.
func TestRun(t *testing.T) {
	leakcheck.Check(t)
	b, err := testbroker.Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	cfg := adsmqtt.Config{Address: b.Addr(), Network: "Line1", NetID: local, InsecurePlain: true, Name: "go-ads example"}

	var out bytes.Buffer
	if err := run(t.Context(), &out, cfg, device, true); err != nil {
		t.Fatal(err)
	}
	if out.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), want)
	}

	// No device on the network any more. The broker still has the documents of the
	// stations that left, which say that they are gone. The request gets no answer,
	// and the error says what to look at.
	out.Reset()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err = run(ctx, &out, cfg, device, false)
	if !errors.Is(err, client.ErrOutcomeUnknown) || !strings.Contains(err.Error(), "does it let 192.0.2.20.1.1 in?") {
		t.Error(err)
	}
	if out.String() != wantGone {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), wantGone)
	}

	// Without TLS and without saying so, nothing connects.
	cfg.InsecurePlain = false
	if err := run(t.Context(), &out, cfg, device, false); !errors.Is(err, adsmqtt.ErrConfig) {
		t.Error(err)
	}
}
