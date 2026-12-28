// SPDX-License-Identifier: MIT

// Command sum reads and writes several variables with one request, a sum command, and
// shows the two kinds of errors that it has: one for the whole command, and one for
// each item. A sum command is not atomic, and its values need not be from one cycle of
// the PLC.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/examples/internal/cli"
	"github.com/otfabric/go-ads/internal/simplc"
)

func main() { cli.Main(run) }

func run(ctx context.Context, w io.Writer, t simplc.Target) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	out := cli.NewPrinter(w)
	if err := byName(ctx, out, t); err != nil {
		return err
	}
	if err := open(ctx, out, t); err != nil {
		return err
	}
	// Some small controllers have no sum commands. The client does not find that
	// out by itself: the option makes every function below send single requests.
	out.Println("with single requests:")
	if err := byName(ctx, out, t, client.WithSingleRequests()); err != nil {
		return err
	}
	return out.Err()
}

// byName reads and writes variables by their names, once.
func byName(ctx context.Context, out *cli.Printer, t simplc.Target, opts ...client.Option) error {
	c, err := t.Dial(ctx, opts...)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = c.Close() }()
	types, err := c.Device(t.Device).Types(ctx)
	if err != nil {
		return fmt.Errorf("types: %w", err)
	}

	names := []string{"Main.motor.speed", "Main.pump.speed", "Recipe.setpoint"}
	// The answers that the client counted tell how many requests this took. The
	// counter of answers is exact when a request returns; that of requests can be a
	// moment behind.
	before := c.Stats().Answers
	speeds, err := client.ReadMany[float64](ctx, types, names)
	if err != nil {
		return fmt.Errorf("read %v: %w", names, err)
	}
	out.Printf("%v: %v, %d requests\n", names, speeds, c.Stats().Answers-before)

	// One name is wrong. The others are read: an *ItemsError has an error for each
	// name, and nil for those that worked. Any other error is for all of them.
	names = []string{"Main.level", "Main.missing", "Main.counter"}
	values, err := client.ReadMany[any](ctx, types, names)
	items, some := errors.AsType[*client.ItemsError](err)
	switch {
	case err == nil:
		return fmt.Errorf("read %v: the device has all of them", names)
	case !some:
		return fmt.Errorf("read %v: %w", names, err)
	}
	for i, name := range names {
		if items.Errors[i] != nil {
			out.Printf("%s: %v\n", name, items.Errors[i])
			continue
		}
		out.Printf("%s: %v\n", name, values[i])
	}

	// Values of different types in one command. When a name or a value does not
	// fit, nothing is written. After that the device can still refuse single items
	// and write the others, which is an *ItemsError again.
	err = client.WriteMany(ctx, types, []string{"Main.level", "Main.name", "Main.pump.bEnabled"}, []any{12, "line 2", true})
	if err != nil {
		return fmt.Errorf("write: %w", err)
	}
	level, err := client.Read[int16](ctx, types, "Main.level")
	if err != nil {
		return fmt.Errorf("read Main.level: %w", err)
	}
	out.Println("Main.level after the write:", level)
	return nil
}

// open reads the same variables again and again, which costs one request for the
// values each time: the handles are open, and the Go types were checked once.
func open(ctx context.Context, out *cli.Printer, t simplc.Target) error {
	c, err := t.Dial(ctx)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = c.Close() }()
	plc := c.Device(t.Device)
	types, err := plc.Types(ctx)
	if err != nil {
		return fmt.Errorf("types: %w", err)
	}

	speeds, err := client.OpenMany[float64](ctx, types, []string{"Main.motor.speed", "Main.pump.speed"})
	if err != nil {
		// With an *ItemsError some are open: CloseMany leaves out those that are nil.
		_ = client.CloseMany(ctx, speeds)
		return fmt.Errorf("open: %w", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = client.CloseMany(ctx, speeds)
	}()
	name, err := client.Open[string](ctx, types, "Main.name")
	if err != nil {
		return fmt.Errorf("open Main.name: %w", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = name.Close(ctx)
	}()

	// Variables of different types, read into the fields of one value.
	var status struct {
		Motor, Pump float64
		Name        string
	}
	read := []client.ReadItem{speeds[0].Into(&status.Motor), speeds[1].Into(&status.Pump), name.Into(&status.Name)}
	if err := client.ReadAll(ctx, read...); err != nil {
		return fmt.Errorf("read all: %w", err)
	}
	out.Printf("status: %+v\n", status)

	// WriteAll sends one command and never a second one. It is not atomic: with
	// an *ItemsError the device has written the items whose error is nil.
	if err := client.WriteAll(ctx, speeds[1].With(450), name.With("line 3")); err != nil {
		return fmt.Errorf("write all: %w", err)
	}
	before := c.Stats().Answers
	if err := client.ReadAll(ctx, read...); err != nil {
		return fmt.Errorf("read all: %w", err)
	}
	// One request has the values. The others ask whether the program is still the
	// one that the types are from.
	out.Printf("status: %+v, %d requests\n", status, c.Stats().Answers-before)

	// The command itself, by index group and offset: one request, and a return
	// code for each item. It converts nothing and checks nothing.
	level, err := plc.Symbol(ctx, "Main.level")
	if err != nil {
		return fmt.Errorf("symbol Main.level: %w", err)
	}
	before = c.Stats().Answers
	results, err := plc.SumRead(ctx, []adscodec.ReadRequest{
		{Group: level.Group, Offset: level.Offset, Length: level.Size},
		{Group: level.Group, Offset: 1 << 30, Length: 2}, // no symbol is there
	})
	if err != nil {
		return fmt.Errorf("sum read: %w", err)
	}
	out.Printf("sum read, %d request:\n", c.Stats().Answers-before)
	for i, r := range results {
		if err := r.Code.Err(); err != nil {
			out.Printf("  item %d: %v\n", i, err)
			continue
		}
		out.Printf("  item %d: % x\n", i, r.Data)
	}
	return nil
}
