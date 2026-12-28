// SPDX-License-Identifier: MIT

package client_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/simplc"
)

// Read and write a variable by its name. The device here is a simulated PLC of this
// module; a program gives the address of its device, and its own AMS address, which
// the device needs a route for.
func Example() {
	plc, err := simplc.Start()
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = plc.Close() }()
	target := plc.Target()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := client.Dial(ctx, target.Address, client.WithLocalAddr(target.Local))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = c.Close() }()
	device := c.Device(target.Device)

	level, err := client.Read[int16](ctx, device, "Main.level")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("level:", level)

	// A failed write is never sent again by the client. The error tells whether
	// doing so is safe.
	err = client.Write[int32](ctx, device, "Main.counter", 0)
	code, refused := errors.AsType[adscodec.ReturnCode](err)
	switch {
	case refused:
		fmt.Println("refused by the device:", code)
	case errors.Is(err, client.ErrNotSent):
		fmt.Println("not sent")
	case errors.Is(err, client.ErrOutcomeUnknown):
		fmt.Println("sent, and no answer: read the value before writing again")
	}
	// Output:
	// level: 0
	// refused by the device: ads: reading or writing not permitted (0x704)
}

// Open a variable once and use it often: each read is one request then.
func ExampleOpen() {
	plc, err := simplc.Start()
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = plc.Close() }()
	target := plc.Target()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := client.Dial(ctx, target.Address, client.WithLocalAddr(target.Local))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = c.Close() }()

	// The types of the device, for structures, arrays and enumerations.
	types, err := c.Device(target.Device).Types(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	// The members of the structure in the PLC, by their names. Open compares
	// the struct with the type, and fails when they do not fit.
	type motor struct {
		Speed   float64
		Enabled bool `ads:"bEnabled"`
		Mode    int16
		Temps   [3]float32
	}
	m, err := client.Open[motor](ctx, types, "Main.motor")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = m.Close(ctx) }()

	v, err := m.Read(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("%+v\n", v)
	// Output:
	// {Speed:1200 Enabled:true Mode:2 Temps:[40 41.5 39]}
}

// Get a value whenever it changes.
func ExampleVariable_Subscribe() {
	plc, err := simplc.Start()
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = plc.Close() }()
	target := plc.Target()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := client.Dial(ctx, target.Address, client.WithLocalAddr(target.Local))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = c.Close() }()
	types, err := c.Device(target.Device).Types(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	level, err := client.Open[int16](ctx, types, "Main.level")
	if err != nil {
		fmt.Println(err)
		return
	}

	// The handler runs on a goroutine of the subscription, one sample at a time.
	// A device sends the value of the moment first.
	samples := make(chan client.TypedSample[int16], 1)
	sub, err := level.Subscribe(ctx, client.SubscribeRequest{}, func(s client.TypedSample[int16]) { samples <- s })
	if err != nil {
		fmt.Println(err)
		return
	}
	first := <-samples
	fmt.Println(first.Value, first.Err)

	if err := level.Write(ctx, 55); err != nil {
		fmt.Println(err)
		return
	}
	second := <-samples
	fmt.Println(second.Value, second.Err)

	// After Unsubscribe the handler is not called again.
	fmt.Println(sub.Unsubscribe(ctx))
	// Output:
	// 0 <nil>
	// 55 <nil>
	// <nil>
}

// Read several variables with one request for their values.
func ExampleReadMany() {
	plc, err := simplc.Start()
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = plc.Close() }()
	target := plc.Target()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := client.Dial(ctx, target.Address, client.WithLocalAddr(target.Local))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = c.Close() }()
	types, err := c.Device(target.Device).Types(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}

	names := []string{"Main.level", "Main.missing", "Main.name"}
	values, err := client.ReadMany[any](ctx, types, names)
	// An *ItemsError has an error for each name, and nil for those that worked.
	// Any other error is for all of them.
	items, some := errors.AsType[*client.ItemsError](err)
	if err != nil && !some {
		fmt.Println(err)
		return
	}
	for i, name := range names {
		if some && items.Errors[i] != nil {
			fmt.Printf("%s: %v\n", name, errors.Is(items.Errors[i], adscodec.CodeSymbolNotFound))
			continue
		}
		fmt.Printf("%s: %v\n", name, values[i])
	}
	// Output:
	// Main.level: 0
	// Main.missing: true
	// Main.name: line 1
}
