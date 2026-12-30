// SPDX-License-Identifier: MIT

// Command tmc makes a simulated device from the .tmc file of a TwinCAT project: the
// types and the symbols of the project, with zeros as values. Package twin has more: start
// values, and values that change. Programs can be tested against both before the machine exists. With -serve it stays up for other clients.
//
// The file has no addresses, and nothing in it says which build a
// device runs. The simulated device is the project as it was built, not the PLC.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"slices"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/examples/internal/cli"
	"github.com/otfabric/go-ads/server"
	"github.com/otfabric/go-ads/tmc"
)

var (
	device = ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851}
	local  = ams.Addr{NetID: ams.NetID{192, 0, 2, 20, 1, 1}, Port: 33000}
)

func main() {
	// A project of Beckhoff, see tmc/testdata/README.md.
	file := flag.String("file", "tmc/testdata/beckhoff_java-sample.tmc", ".tmc file; the default is relative to the root of the repository")
	listen := flag.String("listen", "127.0.0.1:0", "TCP address of the simulated device")
	serve := flag.Bool("serve", false, "go on serving until interrupted, for a client with the NetID "+local.NetID.String()+" on this machine")
	flag.Parse()

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "tmc:", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err = run(ctx, os.Stdout, *file, ln, *serve)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "tmc:", err)
		os.Exit(1)
	}
}

// run serves the project of the file on ln, and closes ln.
func run(ctx context.Context, w io.Writer, file string, ln net.Listener, serve bool) (err error) {
	out := cli.NewPrinter(w)
	s, err := simulate(out, file)
	if err != nil {
		_ = ln.Close()
		return err
	}
	served := make(chan error, 1)
	go func() { served <- s.Serve(ln) }()
	defer func() {
		_ = s.Close()
		if e := <-served; !errors.Is(e, server.ErrClosed) {
			err = errors.Join(err, e)
		}
		wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = errors.Join(err, s.Wait(wait))
	}()

	if err := look(ctx, out, ln.Addr().String()); err != nil {
		return err
	}
	if serve {
		out.Printf("serving %v on %v\n", device, ln.Addr())
		<-ctx.Done()
	}
	return out.Err()
}

// simulate returns a device with the types and symbols of a .tmc file.
func simulate(out *cli.Printer, file string) (*server.Server, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	// The zero Options take the pointer size of the platform that the file names.
	project, err := tmc.Parse(b, tmc.Options{})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if len(project.Modules) == 0 {
		return nil, fmt.Errorf("%s: no module", file)
	}
	module := project.Modules[0] // a PLC project has one
	out.Printf("module %s: %d types, %d symbols, pointers of %d bytes\n", module.Name, len(project.Types), len(module.Symbols), project.PointerSize)
	// Types that the file uses and does not describe. A value of one cannot be
	// converted; its bytes can still be read.
	out.Printf("types without a layout: %v\n", project.Incomplete)

	s, err := server.New(device, server.WithRoute(local.NetID, netip.MustParseAddr("127.0.0.1")))
	if err != nil {
		return nil, err
	}
	if err := s.AddTypes(project.Types...); err != nil {
		return nil, err
	}
	// AddSymbols adds all or none, and refuses a symbol without a size, which a
	// file has for a variable of a structure without members.
	symbols := slices.Clone(module.Symbols)
	for _, v := range symbols {
		if v.Size == 0 {
			out.Printf("left out, no size in the file: %s %s\n", v.Name, v.Type)
		}
	}
	symbols = slices.DeleteFunc(symbols, func(v adscodec.Symbol) bool { return v.Size == 0 })
	// The file does not say which symbols a client may write: all of them, here.
	if err := s.AddSymbols(symbols, true); err != nil {
		return nil, err
	}
	return s, nil
}

// look reads the device as any client does.
func look(ctx context.Context, out *cli.Printer, address string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, err := client.Dial(ctx, address, client.WithLocalAddr(local))
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = c.Close() }()
	plc := c.Device(device)

	symbols, err := plc.Symbols(ctx)
	if err != nil {
		return fmt.Errorf("symbols: %w", err)
	}
	out.Printf("a client finds %d symbols\n", len(symbols))
	types, err := plc.Types(ctx)
	if err != nil {
		return fmt.Errorf("types: %w", err)
	}
	// The first symbol that is a structure, with its members by name.
	for _, v := range symbols {
		if t, ok := types.Lookup(v.Type); !ok || len(t.Members) == 0 {
			continue
		}
		value, err := client.ReadMembers(ctx, types, v.Name)
		if err != nil {
			return fmt.Errorf("read %s: %w", v.Name, err)
		}
		out.Printf("%s %s: %v\n", v.Name, v.Type, value)
		break
	}
	return nil
}
