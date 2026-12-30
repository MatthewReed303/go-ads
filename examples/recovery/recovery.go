// SPDX-License-Identifier: MIT

// Package recovery is a part of a client that writes a value and finds out what became of
// it when something goes wrong. Its test runs it against a simulated PLC with faults.
package recovery

import (
	"context"
	"errors"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
)

const batches = "Main.nBatches"

// SetBatches sets the number of batches, and tries until it is set or ctx ends. To write
// this number twice does no harm. For a counter that is to be raised, or a method that
// starts a motor, that is not so: such a request must not be sent again.
func SetBatches(ctx context.Context, plc *client.Session, device ams.Addr, n uint32) error {
	for {
		err := set(ctx, plc, device, n)
		switch {
		case err == nil:
			return nil
		case ctx.Err() != nil:
			return err
		case errors.Is(err, client.ErrOutcomeUnknown): // it may have been done: set looks first
		case errors.Is(err, client.ErrNotSent): // no connection
		case errors.Is(err, adscodec.CodeBusy): // refused for now
		default: // refused for good
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func set(ctx context.Context, plc *client.Session, device ams.Addr, n uint32) error {
	c, err := plc.Client()
	if err != nil {
		return err
	}
	d := c.Device(device)
	if now, err := client.Read[uint32](ctx, d, batches); err != nil || now == n {
		return err
	}
	return client.Write(ctx, d, batches, n)
}
