// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/examples/internal/extest"
	"github.com/otfabric/go-ads/internal/leakcheck"
)

const want = `serving 192.0.2.10.1.1:851 for 192.0.2.20.1.1
192.0.2.20.1.1 changed a symbol
192.0.2.20.1.1 was refused a symbol: ads: reading or writing not permitted (0x704)
192.0.2.20.1.1 changed the batch
192.0.2.20.1.1 was refused the batch: ads: invalid parameter value (0x706)
192.0.2.20.1.1 changed the state
192.0.2.20.1.1 was refused the state: ads: service is not supported (0x701)
stopped: state Stop, setpoint 65, batch 1002, 1 connections, 0 events dropped
`

// A client does what the comment of the program says, and the program prints it.
func TestRun(t *testing.T) {
	leakcheck.Check(t)
	device := ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851}
	local := ams.Addr{NetID: ams.NetID{192, 0, 2, 20, 1, 1}, Port: 33000}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- run(ctx, &out, ln, device, local.NetID, netip.MustParseAddr("127.0.0.1")) }()

	c, err := client.Dial(ctx, ln.Addr().String(), client.WithLocalAddr(local))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	plc := c.Device(device)

	if info, err := plc.Info(ctx); err != nil || info.Name != "tank" {
		t.Fatalf("%+v, %v", info, err)
	}
	if v, err := client.Read[int16](ctx, plc, "Main.level"); err != nil || v != 40 {
		t.Fatalf("%v, %v", v, err)
	}
	if err := client.Write[int16](ctx, plc, "Main.setpoint", 65); err != nil {
		t.Fatal(err)
	}
	if err := client.Write[int16](ctx, plc, "Main.level", 1); !errors.Is(err, adscodec.CodeInvalidAccess) {
		t.Fatal(err)
	}
	if b, err := plc.Read(ctx, groupBatch, 0, 4); err != nil || binary.LittleEndian.Uint32(b) != 1001 {
		t.Fatalf("%v, %v", b, err)
	}
	if err := plc.Write(ctx, groupBatch, 0, binary.LittleEndian.AppendUint32(nil, 1002)); err != nil {
		t.Fatal(err)
	}
	if err := plc.Write(ctx, groupBatch, 0, make([]byte, 4)); !errors.Is(err, adscodec.CodeInvalidData) {
		t.Fatal(err)
	}
	if err := plc.WriteControl(ctx, adscodec.StateStop, 0, nil); err != nil {
		t.Fatal(err)
	}
	if err := plc.WriteControl(ctx, adscodec.StateReset, 0, nil); !errors.Is(err, adscodec.CodeServiceNotSupported) {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}

	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	extest.Equal(t, out.String(), want)
}
