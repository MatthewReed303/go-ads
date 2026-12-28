// SPDX-License-Identifier: MIT

// Command subscribe prints the values of a variable and the state of a PLC as the
// device sends them, for the time of -watch. Then it shows what a handler that is
// slower than the device does to a subscription.
//
// It writes nothing. Change Main.level or the state of the PLC from elsewhere to see
// more than the first samples.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/examples/internal/cli"
	"github.com/otfabric/go-ads/internal/simplc"
)

func main() {
	watch := flag.Duration("watch", 2*time.Second, "how long to print samples")
	cli.Main(func(ctx context.Context, w io.Writer, t simplc.Target) error { return run(ctx, w, t, *watch) })
}

func run(ctx context.Context, w io.Writer, t simplc.Target, watch time.Duration) error {
	// The handlers run on goroutines of their subscriptions, one for each: the
	// Printer takes care that lines do not mix.
	out := cli.NewPrinter(w)

	dial, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, err := t.Dial(dial)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = c.Close() }()
	plc := c.Device(t.Device)
	types, err := plc.ElementaryTypes(dial) // enough for an INT; plc.Types for structures
	if err != nil {
		return fmt.Errorf("types: %w", err)
	}
	level, err := client.Open[int16](dial, types, "Main.level")
	if err != nil {
		return fmt.Errorf("open Main.level: %w", err)
	}
	// The subscriptions and the handle end with the connection, at the latest.

	// On change, which is the default: the device compares the value every Cycle
	// and sends it when it differs. A change that is undone within a cycle is not
	// seen. A device usually sends the current value first.
	first := make(chan struct{}, 1)
	values, err := level.Subscribe(dial, client.SubscribeRequest{Cycle: 100 * time.Millisecond}, func(s client.TypedSample[int16]) {
		if s.Err != nil {
			// The bytes do not fit the type any more: the program changed.
			out.Printf("Main.level: %v\n", s.Err)
		} else {
			out.Printf("Main.level: %d\n", s.Value)
		}
		select {
		case first <- struct{}{}:
		default:
		}
	})
	if err != nil {
		return fmt.Errorf("subscribe to Main.level: %w", err)
	}
	if err := wait(dial, first, values); err != nil {
		return fmt.Errorf("first sample of Main.level: %w", err)
	}

	states, err := plc.SubscribeState(dial, func(s client.StateSample) {
		if s.Unknown {
			out.Printf("state: the device ended the subscription\n")
		} else {
			out.Printf("state: %v\n", s.State.ADS)
		}
		select {
		case first <- struct{}{}:
		default:
		}
	})
	if err != nil {
		return fmt.Errorf("subscribe to the state: %w", err)
	}
	if err := wait(dial, first, states); err != nil {
		return fmt.Errorf("first state: %w", err)
	}

	// A subscription that ends on its own says why: the connection was lost, the
	// device restarted, or its queue was full. Nothing subscribes again; a
	// client.Session does.
	timer := time.NewTimer(watch)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return ctx.Err()
	case <-values.Done():
		return fmt.Errorf("subscription to Main.level ended: %w", values.Err())
	case <-states.Done():
		return fmt.Errorf("subscription to the state ended: %w", states.Err())
	}

	end, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// After an error the device may go on sending. The client drops those samples.
	if err := errors.Join(values.Unsubscribe(end), states.Unsubscribe(end)); err != nil {
		return fmt.Errorf("unsubscribe: %w", err)
	}
	out.Printf("unsubscribed, %d samples lost\n", values.Lost()+states.Lost())

	if err := slow(end, out, level, client.DropOldest); err != nil {
		return err
	}
	if err := slow(end, out, level, client.FailOnOverflow); err != nil {
		return err
	}
	return out.Err()
}

// slow subscribes with a handler that takes longer than the cycle of the device, and a
// queue for two samples. What happens when the queue is full is the choice of the
// caller: lose the oldest samples and go on, or end the subscription.
func slow(ctx context.Context, out *cli.Printer, level *client.Variable[int16], policy client.OverflowPolicy) error {
	const cycle = 100 * time.Millisecond
	var handled, lost uint64 // of the handler, which runs one call at a time
	sub, err := level.Subscribe(ctx, client.SubscribeRequest{
		Mode:         adscodec.TransCyclic, // a sample every cycle, changed or not
		Cycle:        cycle,
		QueueSamples: 2,
		Overflow:     policy,
	}, func(s client.TypedSample[int16]) {
		handled++
		lost += s.Lost // since the sample before this one
		time.Sleep(cycle*5/2 + cycle/4)
	})
	if err != nil {
		return fmt.Errorf("subscribe to Main.level: %w", err)
	}

	if policy == client.FailOnOverflow {
		// Done is closed when the subscription ended and its handler returned.
		select {
		case <-sub.Done():
		case <-ctx.Done():
			return ctx.Err()
		}
		out.Printf("slow handler, fail on overflow: %v\n", sub.Err())
		return nil
	}

	timer := time.NewTimer(10 * cycle)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return ctx.Err()
	case <-sub.Done():
		return fmt.Errorf("subscription ended: %w", sub.Err())
	}
	if err := sub.Unsubscribe(ctx); err != nil {
		return fmt.Errorf("unsubscribe: %w", err)
	}
	// Unsubscribe does not wait for a handler that runs; Wait does.
	if err := sub.Wait(ctx); err != nil {
		return err
	}
	// Lost counts at once. A Sample tells it only when the next one arrives.
	out.Printf("slow handler, drop oldest: %d samples handled, %d of the lost ones seen by the handler, %d lost in all\n", handled, lost, sub.Lost())
	return nil
}

// wait waits for a signal of a handler.
func wait(ctx context.Context, signal <-chan struct{}, sub *client.Subscription) error {
	select {
	case <-signal:
		return nil
	case <-sub.Done():
		return sub.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}
