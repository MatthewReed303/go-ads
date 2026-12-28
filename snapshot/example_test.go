// SPDX-License-Identifier: MIT

package snapshot_test

import (
	"context"
	"fmt"
	"time"

	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/simplc"
	"github.com/otfabric/go-ads/snapshot"
)

// Compare the persistent variables of a device with what they were. The device is a
// simulated PLC of this module.
func ExampleDiff() {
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

	// Without patterns a snapshot has every persistent variable.
	before, err := snapshot.Take(ctx, device, snapshot.Options{By: "example"})
	if err != nil {
		fmt.Println(err)
		return
	}
	if err := client.Write(ctx, device, "Recipe.setpoint", 80.0); err != nil {
		fmt.Println(err)
		return
	}
	now, err := snapshot.Take(ctx, device, snapshot.Options{By: "example"})
	if err != nil {
		fmt.Println(err)
		return
	}

	// Diff needs no device: both snapshots have their types.
	for _, d := range snapshot.Diff(before, now) {
		if d.Status == snapshot.Same {
			continue
		}
		was, _ := before.Types.Decode("LREAL", d.Old)
		is, _ := now.Types.Decode("LREAL", d.New)
		fmt.Println(d.Name, d.Status, was, is)
	}
	// Output:
	// Recipe.setpoint differs 72.5 80
}
