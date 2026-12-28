// SPDX-License-Identifier: MIT

// Command session is a program that runs unattended: it keeps a subscription over lost
// connections, and writes a value every second, for the time of -for.
//
// A Session connects again and brings its subscriptions back. It repeats no request:
// what the program does with a write that failed is the decision of the program, and
// this one shows the three cases.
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
	d := flag.Duration("for", 5*time.Second, "how long to run")
	cli.Main(func(ctx context.Context, w io.Writer, t simplc.Target) error { return run(ctx, w, t, *d) })
}

func run(ctx context.Context, w io.Writer, t simplc.Target, d time.Duration) error {
	out := cli.NewPrinter(w)

	// The first connection is made here, and its error is returned: a wrong address
	// should not be tried forever. Later ones are tried again and again, after waits
	// between MinWait and MaxWait, each a random part shorter.
	dial, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	sess, err := client.DialSession(dial, t.Address,
		client.Reconnect{MinWait: 100 * time.Millisecond, MaxWait: 200 * time.Millisecond},
		// A request without an answer is given up after this time, and so is a
		// connection on which nothing was ever answered.
		t.Options(client.WithRequestTimeout(2*time.Second))...)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	// For the returns below. After Shutdown it does nothing.
	defer func() { _ = sess.Close() }()

	// By name: the session looks the symbol up again after each interruption. An
	// interruption is never silent: the handler gets a gap before the next sample.
	sub, err := sess.Subscribe(dial, t.Device, "Main.level", client.SubscribeRequest{}, func(u client.Update) {
		if u.Gap != nil {
			out.Printf("gap: %s\n", reason(u.Gap.Reason))
			return
		}
		// A session gives the bytes, as the device sent them.
		v, err := adscodec.DecodeValue("INT", u.Sample.Data)
		if err != nil {
			out.Printf("Main.level: %v\n", err)
			return
		}
		out.Printf("Main.level: %v\n", v)
	})
	if err != nil {
		return fmt.Errorf("subscribe to Main.level: %w", err)
	}

	end := time.NewTimer(d)
	defer end.Stop()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	unknown := false
	for n := int16(1); ; n++ {
		select {
		case <-tick.C:
		case <-end.C:
			return finish(ctx, out, sess, sub)
		case <-ctx.Done():
			return errors.Join(ctx.Err(), finish(context.WithoutCancel(ctx), out, sess, sub))
		case <-sub.Done():
			// The symbol is gone or has another type, or the handler was too slow.
			return fmt.Errorf("subscription to Main.level ended: %w", sub.Err())
		}

		if unknown {
			// The device may or may not have the value of the last write. Look
			// before anything else is written.
			v, err := read(ctx, sess, t)
			if err != nil {
				out.Printf("after a write without an answer: cannot read yet: %s\n", reason(err))
				continue
			}
			out.Printf("after a write without an answer: the device has %d\n", v)
			unknown = false
		}
		err := write(ctx, sess, t, n)
		switch {
		case err == nil:
			out.Printf("write %d: done\n", n)
		case errors.Is(err, client.ErrNotSent):
			// Nothing left this program, so nothing has to be undone. This value
			// is out of date at the next tick, and is not sent later.
			out.Printf("write %d: not sent, %s\n", n, reason(err))
		case errors.Is(err, client.ErrOutcomeUnknown):
			// It was sent, and no valid answer came. Sending it again could write
			// it twice: for a counter or a command that is a fault.
			out.Printf("write %d: outcome unknown, %s\n", n, reason(err))
			unknown = true
		default:
			// The answer of the device: it did not write.
			out.Printf("write %d: refused: %v\n", n, err)
		}
	}
}

func write(ctx context.Context, sess *client.Session, t simplc.Target, n int16) error {
	// Client fails at once without a connection, with ErrNotSent. WaitClient
	// would wait for one, which holds up a cycle of the program.
	c, err := sess.Client()
	if err != nil {
		return err
	}
	return client.Write(ctx, c.Device(t.Device), "Main.level", n)
}

func read(ctx context.Context, sess *client.Session, t simplc.Target) (int16, error) {
	c, err := sess.Client()
	if err != nil {
		return 0, err
	}
	return client.Read[int16](ctx, c.Device(t.Device), "Main.level")
}

// finish ends the session in order: the device is told to drop the subscriptions,
// which it can otherwise keep for a connection that is gone.
func finish(ctx context.Context, out *cli.Printer, sess *client.Session, sub *client.SessionSubscription) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := sess.Shutdown(ctx)
	if errors.Is(err, client.ErrNotSent) {
		// No connection at this moment: there is nobody to tell.
		err = nil
	}
	// Shutdown does not wait for a handler that runs; Wait does. Nothing is printed
	// after that.
	if e := sess.Wait(ctx); e != nil {
		return errors.Join(err, e)
	}
	stats, mine := sess.Stats(), sub.Stats()
	out.Printf("%d connections, failed attempts: %v; subscribed %d times, %d samples, %d gaps, %d lost\n",
		stats.Connections, stats.FailedAttempts > 0, mine.Subscribed, mine.Samples, mine.Gaps, mine.Lost)
	return errors.Join(err, out.Err())
}

// reason is the cause of an error in a word.
func reason(err error) string {
	switch {
	case errors.Is(err, client.ErrConnectionLost):
		return "connection lost"
	case errors.Is(err, client.ErrRestarted):
		return "the device restarted"
	case errors.Is(err, client.ErrInvalidated):
		return "the device ended the subscription"
	case errors.Is(err, client.ErrTimeout):
		return "timeout"
	default:
		return err.Error()
	}
}
