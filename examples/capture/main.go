// SPDX-License-Identifier: MIT

// Command capture says what a recording of ADS traffic has in it: who asked which
// device for what, how often, with how many errors and how fast. It reads a pcap,
// pcapng or Network Monitor file and opens no connection.
//
// A recording can have the values of a plant, and the user name and password of a
// device in a request for a route. This program prints neither.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"

	"github.com/otfabric/go-ads/capture"
	"github.com/otfabric/go-ads/examples/internal/cli"
)

func main() {
	// Recorded from a CX1020 by others; see THIRD_PARTY_NOTICES.md.
	file := flag.String("file", "testdata/captures/iti/unknown_cx1020_route-then-online.pcap", "recording to read; the default is relative to the root of the repository")
	flag.Parse()
	if err := run(context.Background(), os.Stdout, *file); err != nil {
		fmt.Fprintln(os.Stderr, "capture:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, w io.Writer, file string) error {
	// The file is not trusted: Open bounds its size and what it keeps of it, and
	// fails with capture.ErrFormat for anything that is no recording.
	out := cli.NewPrinter(w)
	r, err := capture.Open(file)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	out.Printf("%d exchanges in %v\n\n", len(r.Exchanges), r.End.Sub(r.Start).Round(1e9))

	// The times are those of the place where the recording was made: the network
	// between it and the device is in them.
	// A tabwriter keeps the first error of its writer until Flush.
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "client\tdevice\toperation\trequests\terrors\tmedian\tmax\t")
	for _, t := range r.Traffic() {
		_, _ = fmt.Fprintf(tw, "%v\t%v\t%s\t%d\t%d\t%v\t%v\t\n", t.Client, t.Device, t.Operation(), t.Requests, t.Errors, t.Times.Median, t.Times.Max)
	}
	if err := tw.Flush(); err != nil {
		return err
	}

	out.Println("\nrefused by the device:")
	shown := 0
	for _, e := range r.Exchanges {
		if !e.Failed() {
			continue
		}
		if shown++; shown > 3 {
			continue
		}
		out.Printf("  packet %d, %v: %s: %v\n", e.Frame, e.Device, e.Operation(), e.Code)
	}
	if shown > 3 {
		out.Printf("  and %d more\n", shown-3)
	}

	out.Println("\nsubscriptions:")
	for _, s := range r.Subscriptions {
		what := s.Name // of the symbol, when the recording has the request for its handle
		switch {
		case !s.Requested:
			// It began before the recording: nothing says what it is for.
			what = "from before the recording"
		case what == "":
			what = fmt.Sprintf("group %#x offset %#x", s.Group, s.Offset)
		}
		out.Printf("  handle %d of %v, %s, every %v: %d samples, ended by the client: %v\n", s.Handle, s.Device, what, s.Cycle, s.Samples, s.Ended)
	}

	// A report is as good as its recording. Say what is known to be missing.
	q := r.Quality
	out.Printf("\n%d packets, %d AMS messages; complete: %v (%d unanswered, %d without request, %d gaps, %d malformed)\n",
		q.Packets, q.Messages, q.Complete(), q.Unanswered, q.Unrequested, q.Gaps, q.Malformed)
	// Only the packet numbers: the datagrams have a user name and a password.
	out.Printf("%d discovery datagrams; requests for a route with a password in packets %v\n", r.Datagrams, r.Logins)
	return out.Err()
}
