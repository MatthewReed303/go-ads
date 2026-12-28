// SPDX-License-Identifier: MIT

// Command server is an ADS device: two symbols, an index group that the application
// answers itself, and the state of the device. It serves until it is interrupted, and
// prints every change that a client asked for.
//
// It lets one client in: -client with the AMS NetID, -from with its IP address. That is
// all that plain ADS knows about a client, and a client that is let in can write every
// writable symbol.
package main

import (
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/examples/internal/cli"
	"github.com/otfabric/go-ads/server"
)

// groupBatch is an index group of this application: offset 0 is the number of the
// batch, a UDINT. Beckhoff reserves the groups below 0x1000 and those from 0xF000.
const groupBatch = 0x8000

func main() {
	listen := flag.String("listen", server.DefaultAddress, "TCP address to serve on")
	device := flag.String("device", "192.0.2.10.1.1:851", "AMS address of this device")
	clientID := flag.String("client", "192.0.2.20.1.1", "AMS NetID of the client that is let in")
	from := flag.String("from", "127.0.0.1", "IP address that this client connects from")
	flag.Parse()

	addr, err := ams.ParseAddr(*device)
	if err != nil {
		fmt.Fprintln(os.Stderr, "server: -device:", err)
		os.Exit(2)
	}
	id, err := ams.ParseNetID(*clientID)
	if err != nil {
		fmt.Fprintln(os.Stderr, "server: -client:", err)
		os.Exit(2)
	}
	ip, err := netip.ParseAddr(*from)
	if err != nil {
		fmt.Fprintln(os.Stderr, "server: -from:", err)
		os.Exit(2)
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "server:", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err = run(ctx, os.Stdout, ln, addr, id, ip)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "server:", err)
		os.Exit(1)
	}
}

// run serves the device on ln until ctx ends. It closes ln.
func run(ctx context.Context, w io.Writer, ln net.Listener, device ams.Addr, client ams.NetID, from netip.Addr) error {
	var batch atomic.Uint32
	batch.Store(1001)
	out := cli.NewPrinter(w)

	s, err := server.New(device,
		server.WithRoute(client, from),
		server.WithInfo(adscodec.DeviceInfo{Name: "tank", Major: 1, Minor: 2, Build: 3}),
		// The events come one at a time and in order, on a goroutine of the
		// server. A slow function loses events, which Stats counts.
		server.WithEvents(func(e server.Event) {
			switch e.Kind {
			case server.ChangeDone:
				out.Printf("%v changed %s\n", e.Source.NetID, what(e))
			case server.ChangeRefused:
				out.Printf("%v was refused %s: %v\n", e.Source.NetID, what(e), e.Code)
			}
		}))
	if err != nil {
		_ = ln.Close()
		return err
	}
	// Close is safe to call twice: this one is for the errors below.
	defer func() { _ = s.Close() }()

	// A server keeps the bytes of a value. An INT is two of them, little-endian.
	for _, sym := range []server.Symbol{
		{Name: "Main.level", Type: "INT", Comment: "percent", Data: binary.LittleEndian.AppendUint16(nil, 40)},
		{Name: "Main.setpoint", Type: "INT", Comment: "percent", Writable: true, Data: binary.LittleEndian.AppendUint16(nil, 50)},
	} {
		if err := s.AddSymbol(sym); err != nil {
			_ = ln.Close()
			return err
		}
	}

	// A read handler must not change anything: a client that may only read gets to it.
	err = s.HandleRead(groupBatch, func(_ context.Context, r server.Request) ([]byte, error) {
		if r.Offset != 0 {
			return nil, adscodec.CodeInvalidIndexOffset
		}
		return binary.LittleEndian.AppendUint32(nil, batch.Load()), nil
	})
	if err != nil {
		_ = ln.Close()
		return err
	}
	// A change handler checks what it gets. The code that it returns is the answer to
	// the client; any other error becomes CodeDeviceError.
	err = s.HandleChange(groupBatch, func(_ context.Context, r server.Request) ([]byte, error) {
		if r.Offset != 0 {
			return nil, adscodec.CodeInvalidIndexOffset
		}
		if len(r.Data) != 4 {
			return nil, adscodec.CodeInvalidSize
		}
		n := binary.LittleEndian.Uint32(r.Data)
		if n == 0 {
			return nil, adscodec.CodeInvalidData
		}
		batch.Store(n)
		return nil, nil
	})
	if err != nil {
		_ = ln.Close()
		return err
	}
	// The server does not change its state on its own: the application decides what a
	// client may ask for. This one can be stopped and started, and nothing else.
	s.HandleControl(func(_ context.Context, r server.Request) ([]byte, error) {
		switch r.ADSState {
		case adscodec.StateRun, adscodec.StateStop:
			s.SetState(adscodec.DeviceState{ADS: r.ADSState})
			return nil, nil
		default:
			return nil, adscodec.CodeServiceNotSupported
		}
	})

	out.Printf("serving %v for %v\n", device, client)
	served := make(chan error, 1)
	go func() { served <- s.Serve(ln) }()

	select {
	case err = <-served: // the listener failed: there is nothing to serve any more
	case <-ctx.Done():
		_ = s.Close()
		err = <-served
	}
	if errors.Is(err, server.ErrClosed) {
		err = nil
	}
	// Close does not wait for handlers and events that still run. Wait does, so that
	// nothing is printed after run returned.
	wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if e := s.Wait(wait); e != nil {
		return errors.Join(err, e)
	}

	setpoint, e := s.Value("Main.setpoint")
	if e != nil {
		return errors.Join(err, e)
	}
	stats := s.Stats()
	out.Printf("stopped: state %v, setpoint %d, batch %d, %d connections, %d events dropped\n",
		s.State().ADS, int16(binary.LittleEndian.Uint16(setpoint)), batch.Load(), stats.Accepted, stats.EventsDropped)
	return errors.Join(err, out.Err())
}

// what names the target of a request that changes the device.
func what(e server.Event) string {
	switch {
	case e.Command == adscodec.CmdWriteControl:
		return "the state"
	case e.Group == groupBatch:
		return "the batch"
	case e.Group == adscodec.GroupValueByHandle:
		// The offset is the handle that the client opened. An event does not have
		// the name of the symbol.
		return "a symbol"
	default:
		return fmt.Sprintf("group %#x offset %#x", e.Group, e.Offset)
	}
}
