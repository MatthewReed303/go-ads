// SPDX-License-Identifier: MIT

// Command recorder keeps the traffic of a running client in memory, and says what
// was in it: the report of package capture, without a network tap and without rights.
// With -out it also writes the frames to a pcapng file that Wireshark reads.
//
// The report has names, sizes, times and errors, and no values. The file has every
// value that was read and written, also those that TLS protected on the wire: treat
// it like the data of the plant.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/capture"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/examples/internal/cli"
	"github.com/otfabric/go-ads/internal/simplc"
)

func main() {
	file := flag.String("out", "", "pcapng file to write the frames to, with the values in them")
	cli.Main(func(ctx context.Context, w io.Writer, t simplc.Target) error { return run(ctx, w, t, *file) })
}

func run(ctx context.Context, w io.Writer, t simplc.Target, file string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	// A ring of 1 MiB: when it is full, the oldest frames go, and the report says
	// how many. One Recorder can serve several clients.
	out := cli.NewPrinter(w)
	rec := capture.NewRecorder(1 << 20)
	c, err := t.Dial(ctx, client.WithRecorder(rec))
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = c.Close() }()
	if err := work(ctx, c.Device(t.Device)); err != nil {
		return err
	}

	// The report can be asked for at any time, while the client runs.
	r := rec.Recording()
	out.Printf("from a recorder: %v, %d exchanges, %d frames dropped, complete: %v\n\n",
		r.Reconstructed, len(r.Exchanges), r.Quality.Dropped, r.Quality.Complete())
	// A tabwriter keeps the first error of its writer until Flush.
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "device\toperation\trequests\terrors\tsent\treceived\ttimed\t")
	for _, tr := range r.Traffic() {
		// The times are from handing a request to the connection until its answer
		// was read. They vary, so this prints only how many there are.
		_, _ = fmt.Fprintf(tw, "%v\t%s\t%d\t%d\t%d\t%d\t%d\t\n", tr.Device, tr.Operation(), tr.Requests, tr.Errors, tr.Sent, tr.Received, tr.Times.Count)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	out.Println()
	for _, e := range r.Exchanges {
		if e.Failed() {
			out.Printf("refused: %s %s: %v\n", e.Operation(), e.Name, e.Code)
		}
	}
	for _, s := range r.Subscriptions {
		out.Printf("subscription to %s: %d samples, ended by the client: %v\n", s.Name, s.Samples, s.Ended)
	}

	// The frames themselves, as a file. Reading it again gives the same report.
	var frames bytes.Buffer
	if _, err := rec.WriteTo(&frames); err != nil {
		return fmt.Errorf("write the recording: %w", err)
	}
	if file != "" {
		// Only for the owner: the values of the plant are in it.
		if err := os.WriteFile(file, frames.Bytes(), 0o600); err != nil {
			return err
		}
	}
	again, err := capture.Read(&frames)
	if err != nil {
		return fmt.Errorf("read the recording again: %w", err)
	}
	out.Printf("the file, read again: from a recorder: %v, %d exchanges\n", again.Reconstructed, len(again.Exchanges))
	return out.Err()
}

// work is what the application does: the recorder needs nothing from it.
func work(ctx context.Context, plc *client.Device) error {
	if _, err := plc.State(ctx); err != nil {
		return fmt.Errorf("state: %w", err)
	}
	level, err := plc.Open(ctx, "Main.level")
	if err != nil {
		return fmt.Errorf("open Main.level: %w", err)
	}
	if err := level.Write(ctx, []byte{21, 0}); err != nil {
		return fmt.Errorf("write Main.level: %w", err)
	}
	if _, err := level.Read(ctx); err != nil {
		return fmt.Errorf("read Main.level: %w", err)
	}
	// A request that the device refuses is in the report with its code.
	if _, err := plc.Open(ctx, "Main.missing"); !errors.Is(err, adscodec.CodeSymbolNotFound) {
		return fmt.Errorf("open Main.missing: %w", err)
	}
	first := make(chan struct{}, 1)
	sub, err := level.Subscribe(ctx, client.SubscribeRequest{}, func(client.Sample) {
		select {
		case first <- struct{}{}:
		default:
		}
	})
	if err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}
	select {
	case <-first:
	case <-sub.Done():
		return fmt.Errorf("subscription ended: %w", sub.Err())
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := sub.Unsubscribe(ctx); err != nil {
		return fmt.Errorf("unsubscribe: %w", err)
	}
	return level.Close(ctx)
}
