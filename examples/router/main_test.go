// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/examples/internal/extest"
	"github.com/otfabric/go-ads/internal/simplc"
	"github.com/otfabric/go-ads/server"
)

const want = `forwarding to 192.0.2.10.1.1 for 192.0.2.20.1.1 (full) and 192.0.2.21.1.1 (observe)
connected to 192.0.2.10.1.1
192.0.2.20.1.1 changed 192.0.2.10.1.1:851: Write
connection 1 closed: EOF
192.0.2.21.1.1 refused at 192.0.2.10.1.1:851: Write, more than the client may do (ads: access denied (0x723))
192.0.2.21.1.1 refused at 192.0.2.10.1.1:10000: ReadState, no rule for the port (ads: target port not found (0x6))
connection 2 closed: EOF
connection 3 closed: no route for AMS NetID 192.0.2.22.1.1
connection to 192.0.2.10.1.1 closed
stopped: 3 connections, 0 events dropped
`

// The PLC is on a port of its own, with a route for the router only. An operator, a
// viewer and a client without a rule go through the router.
func TestRun(t *testing.T) {
	loopback := netip.MustParseAddr("127.0.0.1")
	cfg := config{
		PLC:      simplc.Device.NetID,
		Source:   ams.NetID{192, 0, 2, 30, 1, 1},
		Operator: ams.NetID{192, 0, 2, 20, 1, 1},
		Viewer:   ams.NetID{192, 0, 2, 21, 1, 1},
		From:     loopback,
	}
	plc := extest.PLC(t, server.WithRoute(cfg.Source, loopback))
	cfg.PLCAddress = plc.Target().Address

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var out extest.Output
	done := make(chan error, 1)
	go func() { done <- run(ctx, &out, ln, cfg) }()

	// as runs f with a client that has a NetID, one after the other: a router
	// keeps one connection for each IP address. The router reports the end of a
	// connection when it has seen it, which is after Close has returned here, and
	// events of different connections have no order among them: the next client
	// comes when the router has said that this one is gone.
	connection := 0
	as := func(id ams.NetID, closed string, f func(c *client.Client, plc *client.Device)) {
		t.Helper()
		c, err := client.Dial(ctx, ln.Addr().String(), client.WithLocalAddr(ams.Addr{NetID: id, Port: 33000}))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		f(c, c.Device(simplc.Device))
		if err := c.Close(); err != nil {
			t.Error(err)
		}
		connection++
		out.WaitFor(t, fmt.Sprintf("connection %d closed: %s", connection, closed))
	}
	as(cfg.Operator, "EOF", func(c *client.Client, plc *client.Device) {
		if err := client.Write[int16](ctx, plc, "Main.level", 30); err != nil {
			t.Error(err)
		}
	})
	as(cfg.Viewer, "EOF", func(c *client.Client, plc *client.Device) {
		if v, err := client.Read[int16](ctx, plc, "Main.level"); err != nil || v != 30 {
			t.Error(v, err)
		}
		if err := client.Write[int16](ctx, plc, "Main.level", 31); !errors.Is(err, adscodec.CodeAccessDenied) {
			t.Error(err)
		}
		// A device that the router does not forward to, and one that is in no rule:
		// the system service of the PLC.
		if _, err := c.Device(ams.Addr{NetID: ams.NetID{192, 0, 2, 99, 1, 1}, Port: 851}).State(ctx); !errors.Is(err, adscodec.CodeTargetMachineNotFound) {
			t.Error(err)
		}
		_, err := c.Device(ams.Addr{NetID: cfg.PLC, Port: adscodec.PortSystemService}).State(ctx)
		if !errors.Is(err, adscodec.CodeTargetPortNotFound) {
			t.Error(err)
		}
	})
	// A third NetID has a route to nothing: the router closes its connection.
	as(ams.NetID{192, 0, 2, 22, 1, 1}, "no route for AMS NetID 192.0.2.22.1.1", func(_ *client.Client, plc *client.Device) {
		if _, err := plc.State(ctx); !errors.Is(err, client.ErrConnectionLost) {
			t.Error(err)
		}
	})
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	extest.Equal(t, out.String(), want)
	if v, err := plc.Get("Main.level", "INT"); err != nil || fmt.Sprint(v) != "30" {
		t.Error(v, err)
	}
}
