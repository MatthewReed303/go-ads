// SPDX-License-Identifier: MIT

// Command serial reads and writes a variable of a device over a serial line. Without
// -port it talks to a simulated device over a line in memory, with the same frames,
// checksums and confirmations.
//
// A serial line has no login and no encryption, and does not prove who is at the
// other end. A frame carries at most adsserial.MaxData bytes of ADS data.
package main

import (
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"sync"
	"time"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
	"github.com/otfabric/go-serial"

	"github.com/otfabric/go-ads/adsserial"
)

func main() {
	port := flag.String("port", "", "serial port, such as /dev/ttyUSB0 or COM3; empty for a simulated device")
	baud := flag.Int("baud", 9600, "speed of the line, which has to be that of the other end")
	deviceAddr := flag.String("device", "192.0.2.10.1.1:851", "AMS address of the device")
	localAddr := flag.String("local", "192.0.2.20.1.1:33000", "AMS address of this program")
	flag.Parse()

	device, err := ams.ParseAddr(*deviceAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "serial: -device:", err)
		os.Exit(2)
	}
	local, err := ams.ParseAddr(*localAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "serial: -local:", err)
		os.Exit(2)
	}

	rate, err := serial.ParseBaudRate(*baud)
	if err != nil {
		fmt.Fprintln(os.Stderr, "serial: -baud:", err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err = start(ctx, *port, rate, device, local)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "serial:", err)
		os.Exit(1)
	}
}

func start(ctx context.Context, port string, baud serial.BaudRate, device, local ams.Addr) (err error) {
	if port != "" {
		// 8 data bits, no parity and 1 stop bit unless the Config says otherwise.
		open := adsserial.Port(serial.Config{Address: port, BaudRate: baud})
		return run(ctx, os.Stdout, open, device, local)
	}
	open, stop, err := simulate(ctx, device, local.NetID)
	if err != nil {
		return fmt.Errorf("simulated device: %w", err)
	}
	defer func() { err = errors.Join(err, stop()) }()
	return run(ctx, os.Stdout, open, device, local)
}

func run(ctx context.Context, w io.Writer, open adsserial.Open, device, local ams.Addr) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Output that cannot be written, as to a closed pipe, is the error of run.
	var printed error
	printf := func(format string, args ...any) {
		if printed == nil {
			_, printed = fmt.Fprintf(w, format, args...)
		}
	}

	// The zero Config is for a line between two devices. It sends no frame again:
	// a receiver that does not throw away a repeated frame would carry out a write
	// twice, and Beckhoff does not say that receivers do.
	c, err := adsserial.Dial(ctx, open, adsserial.Config{}, client.WithLocalAddr(local))
	if err != nil {
		return fmt.Errorf("open the line: %w", err)
	}
	defer func() { _ = c.Close() }()
	plc := c.Device(device)

	state, err := plc.State(ctx)
	if err != nil {
		// A frame that nobody confirmed ends the connection, with
		// adsserial.ErrNoAcknowledge: wrong speed, wrong wiring, or nobody there.
		return fmt.Errorf("state: %w", err)
	}
	printf("state: %v\n", state.ADS)

	level, err := client.Read[int16](ctx, plc, "Main.level")
	if err != nil {
		return fmt.Errorf("read Main.level: %w", err)
	}
	printf("Main.level: %d\n", level)
	// After client.ErrOutcomeUnknown the device may have the value: the request
	// was on the line, and its confirmation or its answer was lost. Read before
	// writing again.
	if err := client.Write(ctx, plc, "Main.level", level+1); err != nil {
		return fmt.Errorf("write Main.level: %w", err)
	}
	if level, err = client.Read[int16](ctx, plc, "Main.level"); err != nil {
		return fmt.Errorf("read Main.level: %w", err)
	}
	printf("Main.level after the write: %d\n", level)

	// Beckhoff has not published how a longer packet is divided, so there are no
	// longer ones: the request is refused here, and the connection stays.
	symbol, err := plc.Symbol(ctx, "Main.recipe")
	if err != nil {
		return fmt.Errorf("symbol Main.recipe: %w", err)
	}
	_, err = plc.Read(ctx, symbol.Group, symbol.Offset, int(symbol.Size))
	if !errors.Is(err, client.ErrNotSent) {
		return fmt.Errorf("read %d bytes in one frame: %w", symbol.Size, err)
	}
	printf("Main.recipe, %d bytes, more than the %d of a frame: not sent\n", symbol.Size, adsserial.MaxData)
	// In two parts it fits.
	half := symbol.Size / 2
	for _, part := range [][2]uint32{{0, half}, {half, symbol.Size - half}} {
		b, err := plc.Read(ctx, symbol.Group, symbol.Offset+part[0], int(part[1]))
		if err != nil {
			return fmt.Errorf("read a part of Main.recipe: %w", err)
		}
		printf("Main.recipe, bytes %d to %d: %d read\n", part[0], part[0]+part[1]-1, len(b))
	}
	return printed
}

// simulate serves a device at one end of a line in memory, and returns how to open
// the other end. stop ends the device.
func simulate(ctx context.Context, device ams.Addr, peer ams.NetID) (open adsserial.Open, stop func() error, err error) {
	// WithPeer lets the one client of the line in. The line does not prove its
	// NetID: whoever is on the line is that client.
	s, err := server.New(device, server.WithPeer(peer))
	if err != nil {
		return nil, nil, err
	}
	for _, sym := range []server.Symbol{
		{Name: "Main.level", Type: "INT", Writable: true, Data: binary.LittleEndian.AppendUint16(nil, 41)},
		{Name: "Main.recipe", Type: "ARRAY [0..149] OF INT", Size: 300},
	} {
		if err := s.AddSymbol(sym); err != nil {
			return nil, nil, err
		}
	}
	near, far := newLine()
	ln, err := adsserial.Listen(ctx, far, adsserial.Config{}, peer)
	if err != nil {
		return nil, nil, err
	}
	served := make(chan error, 1)
	go func() { served <- s.Serve(ln) }()
	stop = func() error {
		err := s.Close()
		if e := <-served; !errors.Is(e, server.ErrClosed) {
			err = errors.Join(err, e)
		}
		wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return errors.Join(err, s.Wait(wait))
	}
	return near, stop, nil
}

// newLine returns the two ends of a line in memory. Each can be opened again after
// it was closed, as a port can.
func newLine() (near, far adsserial.Open) {
	var mu sync.Mutex
	a, b := net.Pipe()
	end := func(mine, other *net.Conn) adsserial.Open {
		return func(context.Context) (io.ReadWriteCloser, error) {
			mu.Lock()
			defer mu.Unlock()
			// A pipe whose end was closed is of no use: lay a new line. The other
			// side gets its end when it opens again.
			if err := (*mine).SetDeadline(time.Time{}); err != nil {
				*mine, *other = net.Pipe()
			}
			return *mine, nil
		}
	}
	return end(&a, &b), end(&b, &a)
}
