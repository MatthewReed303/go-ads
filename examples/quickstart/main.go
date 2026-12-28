// SPDX-License-Identifier: MIT

// Command quickstart reads and writes a variable of a PLC, and shows what a failed
// request means. Without -address it starts a simulated device in this process.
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
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

func main() {
	address := flag.String("address", "", "AMS router of the device, a host with an optional port; empty for a simulated device")
	netID := flag.String("netid", "192.0.2.10.1.1", "AMS NetID of the device")
	local := flag.String("local", "192.0.2.20.1.1", "AMS NetID of this program; the device needs a route for it")
	flag.Parse()

	device, err := ams.ParseNetID(*netID)
	if err != nil {
		fmt.Fprintln(os.Stderr, "quickstart: -netid:", err)
		os.Exit(2)
	}
	me, err := ams.ParseNetID(*local)
	if err != nil {
		fmt.Fprintln(os.Stderr, "quickstart: -local:", err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err = run(ctx, os.Stdout, *address, ams.Addr{NetID: device, Port: 851}, ams.Addr{NetID: me, Port: 33000})
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "quickstart:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, w io.Writer, address string, device, local ams.Addr) (err error) {
	if address == "" {
		var stop func() error
		if address, stop, err = simulate(device, local.NetID); err != nil {
			return fmt.Errorf("simulated device: %w", err)
		}
		defer func() { err = errors.Join(err, stop()) }()
	}
	// Output that cannot be written, as to a closed pipe, is the error of run.
	var printed error
	printf := func(format string, args ...any) {
		if printed == nil {
			_, printed = fmt.Fprintf(w, format, args...)
		}
	}
	// Every request below ends with this context at the latest, whatever the
	// device does.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	// One Client is one connection to one AMS router. Share it: a router keeps one
	// connection for each IP address.
	c, err := client.Dial(ctx, address, client.WithLocalAddr(local))
	if err != nil {
		return fmt.Errorf("connect to %s: %w", address, err)
	}
	defer func() { _ = c.Close() }() // for the returns below; see the end
	plc := c.Device(device)

	// ADS has no handshake. The first request tells whether the device has a route
	// for the NetID of this program: without one it does not answer.
	info, err := plc.Info(ctx)
	if err != nil {
		return fmt.Errorf("no answer from %v (does it have a route for %v?): %w", device, local.NetID, err)
	}
	state, err := plc.State(ctx)
	if err != nil {
		return fmt.Errorf("state: %w", err)
	}
	printf("device %s %d.%d.%d, state %v\n", info.Name, info.Major, info.Minor, info.Build, state.ADS)

	level, err := client.Read[int16](ctx, plc, "Main.level")
	if err != nil {
		return fmt.Errorf("read Main.level: %w", err)
	}
	printf("Main.level: %d\n", level)

	// The client never sends a request twice. After a failed write, the error says
	// whether sending it again is safe.
	if err := client.Write[int16](ctx, plc, "Main.level", level+1); err != nil {
		return fmt.Errorf("write Main.level: %s: %w", outcome(err), err)
	}
	if level, err = client.Read[int16](ctx, plc, "Main.level"); err != nil {
		return fmt.Errorf("read Main.level: %w", err)
	}
	printf("Main.level after the write: %d\n", level)

	// Three requests that fail, each in another way.
	_, err = client.Read[int16](ctx, plc, "Main.missing")
	printf("read Main.missing: %s\n", outcome(err))
	err = client.Write[int32](ctx, plc, "Main.counter", 0)
	printf("write Main.counter: %s\n", outcome(err))
	if err := c.Close(); err != nil {
		return fmt.Errorf("close: %w", err)
	}
	err = client.Write[int16](ctx, plc, "Main.level", 0)
	printf("write after Close: %s\n", outcome(err))
	return printed
}

// outcome says what a failed request means for the caller.
func outcome(err error) string {
	code, refused := errors.AsType[adscodec.ReturnCode](err)
	switch {
	case err == nil:
		return "done"
	case refused && code == adscodec.CodeSymbolNotFound:
		return "the device has no such symbol"
	case refused:
		// The answer of the device itself: it did not do what was asked.
		return fmt.Sprintf("refused by the device: %v", code)
	case errors.Is(err, client.ErrNotSent):
		// Nothing left this program. Trying again cannot do it twice.
		return "not sent"
	case errors.Is(err, client.ErrOutcomeUnknown):
		// A timeout or a lost connection after the request left. The device may have
		// done it: read the value before deciding to write again.
		return "outcome unknown"
	default:
		return err.Error()
	}
}

// simulate serves a device with two variables on a free loopback port, for a client
// with the NetID local that connects from this machine. stop ends it and returns why
// it stopped serving, if that was not stop itself.
func simulate(device ams.Addr, local ams.NetID) (address string, stop func() error, err error) {
	s, err := server.New(device,
		server.WithRoute(local, netip.MustParseAddr("127.0.0.1")),
		server.WithInfo(adscodec.DeviceInfo{Name: "quickstart", Major: 1}))
	if err != nil {
		return "", nil, err
	}
	// A server keeps the bytes of a value: an INT and a DINT are little-endian.
	symbols := []server.Symbol{
		{Name: "Main.level", Type: "INT", Writable: true, Data: binary.LittleEndian.AppendUint16(nil, 41)},
		{Name: "Main.counter", Type: "DINT", Data: binary.LittleEndian.AppendUint32(nil, 7)},
	}
	for _, sym := range symbols {
		if err := s.AddSymbol(sym); err != nil {
			return "", nil, err
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	served := make(chan error, 1)
	go func() { served <- s.Serve(ln) }()
	stop = func() error {
		err := s.Close()
		if e := <-served; !errors.Is(e, server.ErrClosed) {
			err = errors.Join(err, e)
		}
		// Close does not wait for the goroutines of the server; Wait does.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return errors.Join(err, s.Wait(ctx))
	}
	return ln.Addr().String(), stop, nil
}
