// SPDX-License-Identifier: MIT

// Command twin is a simulated PLC from a TwinCAT project file and a scenario, both of which
// are here: a tank that fills and drains, a method, and things that go wrong. No TwinCAT is
// needed for it.
//
// It moves the time by itself and shows what a client sees. With -serve it runs in real
// time until it is interrupted, for clients in any language.
package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/examples/internal/cli"
	"github.com/otfabric/go-ads/server"
	"github.com/otfabric/go-ads/tmc"
	"github.com/otfabric/go-ads/twin"
)

var (
	//go:embed Tank.tmc
	tank []byte
	//go:embed scenario.json
	script []byte
)

// lost is the name of a fault.
const lost = "lost answer"

var local = ams.Addr{NetID: ams.NetID{192, 0, 2, 20, 1, 1}, Port: 33000}

func main() {
	listen := flag.String("listen", "127.0.0.1:0", "TCP address of the simulated PLC; TwinCAT has port 48898")
	serve := flag.Bool("serve", false, "run in real time until interrupted. Every client that reaches the address can read and write")
	flag.Parse()

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "twin:", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err = run(ctx, os.Stdout, ln, *serve)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "twin:", err)
		os.Exit(1)
	}
}

// run serves the tank on ln, and closes ln.
func run(ctx context.Context, w io.Writer, ln net.Listener, serve bool) (err error) {
	out := cli.NewPrinter(w)
	happened := make(chan struct{}, 1) // the answer of the write was lost
	plc, err := simulate(!serve, func(e twin.Event) {
		if e.Kind == twin.FaultHappened && e.Fault == lost { // once: see Times
			happened <- struct{}{}
		}
	})
	if err != nil {
		_ = ln.Close()
		return err
	}
	served := make(chan error, 1)
	go func() { served <- plc.Server().Serve(ln) }()
	defer func() {
		wait, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err = errors.Join(err, plc.Close(wait))
		if e := <-served; !errors.Is(e, server.ErrClosed) {
			err = errors.Join(err, e)
		}
	}()
	if serve {
		out.Printf("serving %v on %v\n", twin.DefaultAddr, ln.Addr())
		<-ctx.Done()
		return out.Err()
	}
	if err := look(ctx, out, plc, ln.Addr().String(), happened); err != nil {
		return err
	}
	return out.Err()
}

func simulate(simulated bool, events func(twin.Event)) (*twin.Twin, error) {
	project, err := tmc.Parse(tank, tmc.Options{})
	if err != nil {
		return nil, err
	}
	scenario, err := twin.ParseScenario(script, twin.ScenarioLimits{})
	if err != nil {
		return nil, err
	}
	return twin.New(project, twin.Options{
		Scenario:  scenario,
		Simulated: simulated,
		Writable:  true, // the project does not say what a client may write
		Events:    events,
		Server:    []server.Option{server.InsecureAllowAnyClient()}, // or server.WithRoute for each client
	})
}

// look is a client of the tank, while the time is moved by hand.
func look(ctx context.Context, out *cli.Printer, plc *twin.Twin, address string, happened <-chan struct{}) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	c, err := client.Dial(ctx, address, client.WithLocalAddr(local))
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = c.Close() }()
	device := c.Device(twin.DefaultAddr)

	types, err := device.Types(ctx)
	if err != nil {
		return err
	}
	drain, err := device.OpenMethod(ctx, types, "Main.fbTank", "Drain")
	if err != nil {
		return err
	}

	for range 2 {
		if err := plc.Advance(ctx, 10*time.Second); err != nil {
			return err
		}
		level, err := client.Read[float64](ctx, device, "Main.fbTank.fLevel")
		if err != nil {
			return err
		}
		state, err := client.Read[int16](ctx, device, "Main.fbTank.eState")
		if err != nil {
			return err
		}
		out.Printf("%v: level %.1f %%, state %d\n", plc.Now(), level, state)
	}

	// From 20 s to 30 s the scenario refuses the method, as a tank that is busy does.
	for range 2 {
		result, err := drain.Call(ctx, map[string]any{"fDownTo": 10.0})
		switch {
		case errors.Is(err, adscodec.CodeBusy):
			out.Printf("%v: Drain is refused: busy\n", plc.Now())
		case err != nil:
			return err
		default:
			out.Printf("%v: Drain returns %v\n", plc.Now(), result.Return)
		}
		if err := plc.Advance(ctx, 10*time.Second); err != nil {
			return err
		}
	}

	// The PLC does what the next write asks for, and its answer never comes.
	if err := plc.Advance(ctx, 10*time.Second); err != nil {
		return err
	}
	if err := plc.SetFault(twin.Fault{Name: lost, Kind: server.FaultLoseAnswer, Symbols: []string{"Main.nBatches"}, Operations: []server.Operation{server.OperationWrite}, Times: 1}); err != nil {
		return err
	}
	write, giveUp := context.WithCancel(ctx)
	go func() {
		select {
		case <-happened:
		case <-write.Done():
		}
		giveUp()
	}()
	err = client.Write(write, device, "Main.nBatches", uint32(101))
	giveUp()
	if !errors.Is(err, client.ErrOutcomeUnknown) {
		return fmt.Errorf("a write without an answer: %w", err)
	}
	batches, err := client.Read[uint32](ctx, device, "Main.nBatches")
	if err != nil {
		return err
	}
	out.Printf("%v: a write got no answer, and was done: %d\n", plc.Now(), batches)

	// A restart ends the connection. The persistent value stays.
	if _, err := plc.Restart(); err != nil {
		return err
	}
	if _, err := device.State(ctx); err == nil {
		return errors.New("the connection survived a restart")
	}
	again, err := client.Dial(ctx, address, client.WithLocalAddr(local))
	if err != nil {
		return fmt.Errorf("connect again: %w", err)
	}
	defer func() { _ = again.Close() }()
	if batches, err = client.Read[uint32](ctx, again.Device(twin.DefaultAddr), "Main.nBatches"); err != nil {
		return err
	}
	out.Printf("%v: after a restart: %d\n", plc.Now(), batches)
	return nil
}
