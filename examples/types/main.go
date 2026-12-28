// SPDX-License-Identifier: MIT

// Command types reads and writes a structure of a PLC as a Go struct, and as members
// by name. The type table of the device says how the bytes are laid out, and a Go type
// that does not fit is refused before anything is read or written.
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

// Motor is ST_Motor of the PLC. Every member has a field, with the same name or with
// the name in its tag.
type Motor struct {
	Speed   float64
	Enabled bool `ads:"bEnabled"`
	Mode    Mode
	Temps   [3]float32
}

// Mode is E_Mode, an enumeration on an INT.
type Mode int16

func main() { cli.Main(run) }

func run(ctx context.Context, w io.Writer, t simplc.Target) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out := cli.NewPrinter(w)
	c, err := t.Dial(ctx)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = c.Close() }()
	plc := c.Device(t.Device)

	// Reading the table is the expensive part: keep it, and open every variable
	// with it. It is stale after a download or an online change, see open.
	types, err := plc.Types(ctx)
	if err != nil {
		return fmt.Errorf("types: %w", err)
	}
	st, ok := types.Lookup("ST_Motor")
	if !ok {
		return errors.New("the device has no type ST_Motor")
	}
	out.Printf("ST_Motor, %d bytes\n", st.Size)
	for _, m := range st.Members {
		out.Printf("  %-8s %-20s at %d\n", m.Name, m.Type, m.Offset)
	}

	motor, types, err := open[Motor](ctx, plc, types, "Main.motor")
	if err != nil {
		return err
	}
	// The handle takes up room at the device until it is released. The context of
	// run may have ended by then.
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = motor.Close(ctx)
	}()

	v, err := motor.Read(ctx)
	if err != nil {
		return fmt.Errorf("read Main.motor: %w", err)
	}
	// EnumName takes the integer types of Go, not a type made of one.
	mode, _ := types.EnumName("E_Mode", int16(v.Mode))
	out.Printf("Main.motor: %+v, mode %s\n", v, mode)

	// A write of the whole structure. When it fails with client.ErrOutcomeUnknown the
	// device may have it: read the variable before writing again.
	v.Speed, v.Mode = 900, 1
	if err := motor.Write(ctx, v); err != nil {
		return fmt.Errorf("write Main.motor: %w", err)
	}

	// The same variable without a Go type: a map by the names of the members.
	members, err := client.ReadMembers(ctx, types, "Main.motor")
	if err != nil {
		return fmt.Errorf("read the members of Main.motor: %w", err)
	}
	out.Printf("Main.motor after the write: %v\n", members)

	// Some members only. The others keep the values that the PLC has.
	err = client.WriteMembers(ctx, types, "Main.pump", map[string]any{"speed": 300.0, "mode": "Manual"})
	if err != nil {
		return fmt.Errorf("write members of Main.pump: %w", err)
	}
	pump, err := client.Read[Motor](ctx, types, "Main.pump")
	if err != nil {
		return fmt.Errorf("read Main.pump: %w", err)
	}
	out.Printf("Main.pump after two members: %+v\n", pump)

	// Members and elements have names of their own, and a pattern finds them.
	speeds, err := types.Find(ctx, "Main.*.speed")
	if err != nil {
		return fmt.Errorf("find: %w", err)
	}
	names := make([]string, len(speeds))
	for i, s := range speeds {
		names[i] = s.Name
	}
	values, err := client.ReadMany[float64](ctx, types, names)
	if err != nil {
		return fmt.Errorf("read %v: %w", names, err)
	}
	out.Printf("%v: %v\n", names, values)

	// A Go type that cannot hold the values of the PLC type is refused, and nothing
	// is sent for the variable.
	type narrow struct {
		Speed   float32 // an LREAL needs a float64
		Enabled bool    `ads:"bEnabled"`
		Mode    Mode
		Temps   [3]float32
	}
	_, err = client.Read[narrow](ctx, types, "Main.motor")
	if !errors.Is(err, adscodec.ErrMapping) {
		return fmt.Errorf("read Main.motor as a type that does not fit: %w", err)
	}
	out.Printf("a struct that does not fit: %v\n", err)
	return out.Err()
}

// open opens a variable. When the program of the device changed since the types were
// read, it reads them once more and returns the new table, which the caller has to
// use from then on. Opening sends nothing that changes the device, so doing it twice
// is safe; a write must not be repeated this way without a look at the value.
func open[T any](ctx context.Context, plc *client.Device, types *client.Types, name string) (*client.Variable[T], *client.Types, error) {
	v, err := client.Open[T](ctx, types, name)
	if errors.Is(err, client.ErrStaleTypes) {
		if types, err = plc.Types(ctx); err != nil {
			return nil, nil, fmt.Errorf("types: %w", err)
		}
		v, err = client.Open[T](ctx, types, name)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("open %s: %w", name, err)
	}
	return v, types, nil
}
