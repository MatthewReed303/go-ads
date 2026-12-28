// SPDX-License-Identifier: MIT

// Package cli is the main function that the examples for one device share: the flags
// that say where the device is, and a simulated one when they say nothing.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/simplc"
)

// Main parses the flags, also those that the example defined before, and calls run.
// It ends the process: with 0, with 1 when run failed, and with 2 for a wrong flag.
func Main(run func(ctx context.Context, w io.Writer, t simplc.Target) error) {
	MainWith(func() (*simplc.PLC, error) { return simplc.Start() }, simplc.Device, run)
}

// MainWith is Main for an example that needs another simulated device than the PLC:
// start makes it, and device is its AMS address.
func MainWith(start func() (*simplc.PLC, error), simulated ams.Addr, run func(ctx context.Context, w io.Writer, t simplc.Target) error) {
	address := flag.String("address", "", "AMS router of the device, a host with an optional port; empty for the simulated PLC")
	device := flag.String("device", simulated.String(), "AMS address of the device, NetID:port")
	local := flag.String("local", simplc.Local.String(), "AMS address of this program; the device needs a route for its NetID")
	flag.Parse()
	os.Exit(main(start, run, *address, *device, *local))
}

func main(start func() (*simplc.PLC, error), run func(ctx context.Context, w io.Writer, t simplc.Target) error, address, device, local string) int {
	name := filepath.Base(os.Args[0])
	t := simplc.Target{Address: address}
	var err error
	if t.Device, err = ams.ParseAddr(device); err != nil {
		fmt.Fprintf(os.Stderr, "%s: -device: %v\n", name, err)
		return 2
	}
	if t.Local, err = ams.ParseAddr(local); err != nil {
		fmt.Fprintf(os.Stderr, "%s: -local: %v\n", name, err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if address == "" {
		plc, err := start()
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: simulated device: %v\n", name, err)
			return 1
		}
		t = plc.Target()
		err = run(ctx, os.Stdout, t)
		if err = errors.Join(err, plc.Close()); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
			return 1
		}
		return 0
	}
	if err := run(ctx, os.Stdout, t); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		return 1
	}
	return 0
}
