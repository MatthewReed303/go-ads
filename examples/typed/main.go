// SPDX-License-Identifier: MIT

// Command typed uses Go code that was generated from a TwinCAT project: a wrong name or a
// wrong type does not compile, and a device with other types is refused before anything is
// read or written.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"time"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/examples/internal/cli"
	"github.com/otfabric/go-ads/examples/typed/internal/tank"
	"github.com/otfabric/go-ads/server"
	"github.com/otfabric/go-ads/tmc"
	"github.com/otfabric/go-ads/twin"
)

//go:generate go run ./gen -in ../twin/Tank.tmc -package tank -out internal/tank/tank.go

var local = ams.Addr{NetID: ams.NetID{192, 0, 2, 20, 1, 1}, Port: 33000}

func main() {
	// The project that the code is from; the default is relative to the root of the
	// repository.
	file := "examples/twin/Tank.tmc"
	if len(os.Args) > 1 {
		file = os.Args[1]
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	b, err := os.ReadFile(file) //nolint:gosec // the file that the user names
	if err == nil {
		err = run(ctx, os.Stdout, b)
	}
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "typed:", err)
		os.Exit(1)
	}
}

// run serves the project in a .tmc file as a simulated device, and uses it.
func run(ctx context.Context, w io.Writer, file []byte) (err error) {
	project, err := tmc.Parse(file, tmc.Options{})
	if err != nil {
		return err
	}
	device, err := twin.New(project, twin.Options{Writable: true, Server: []server.Option{server.InsecureAllowAnyClient()}})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return errors.Join(err, device.Close(ctx))
	}
	served := make(chan error, 1)
	go func() { served <- device.Server().Serve(ln) }()
	defer func() {
		wait, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err = errors.Join(err, device.Close(wait))
		if e := <-served; !errors.Is(e, server.ErrClosed) {
			err = errors.Join(err, e)
		}
	}()

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c, err := client.Dial(ctx, ln.Addr().String(), client.WithLocalAddr(local))
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	out := cli.NewPrinter(w)
	if err := use(ctx, out, c.Device(twin.DefaultAddr)); err != nil {
		return err
	}
	return out.Err()
}

func use(ctx context.Context, out *cli.Printer, device *client.Device) error {
	types, err := device.Types(ctx)
	if err != nil {
		return err
	}
	state, err := tank.MainFbTank.Read(ctx, types)
	if err != nil {
		return err
	}
	out.Printf("the tank is %v at %.0f %%\n", state.EState, state.FLevel)

	settings, err := tank.MainStSettings.Read(ctx, types)
	if err != nil {
		return err
	}
	settings.FHigh = 90
	if err := tank.MainStSettings.Write(ctx, types, settings); err != nil {
		return err
	}
	out.Printf("%s fills to %.0f %%, within %v\n", settings.SName, settings.FHigh, settings.TTimeout)

	// A function block cannot be written, and this does not compile:
	//	tank.MainFbTank.Write(ctx, types, state)
	return nil
}
