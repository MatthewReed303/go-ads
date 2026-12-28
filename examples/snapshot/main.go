// SPDX-License-Identifier: MIT

// Command snapshot keeps the persistent variables of a PLC in a file, compares the
// file with the device later, and writes the values back.
//
//	snapshot -do take -file recipe.json
//	snapshot -do compare -file recipe.json
//	snapshot -do restore -file recipe.json [-running]
//
// A snapshot is not the state of one moment, and a restore is not atomic. A restore
// replaces values of a running machine: the values that it replaces go to a second
// file first, and the PLC has to be stopped unless -running says otherwise.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/examples/internal/cli"
	"github.com/otfabric/go-ads/internal/simplc"
	"github.com/otfabric/go-ads/snapshot"
)

func main() {
	do := flag.String("do", "take", "take, compare or restore")
	file := flag.String("file", "snapshot.json", "file of the snapshot")
	running := flag.Bool("running", false, "restore also while the PLC runs: the program can overwrite a value, or work with half of them")
	cli.Main(func(ctx context.Context, w io.Writer, t simplc.Target) error {
		return run(ctx, w, t, *do, *file, *running)
	})
}

func run(ctx context.Context, w io.Writer, t simplc.Target, do, file string, running bool) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c, err := t.Dial(ctx)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = c.Close() }()
	plc := c.Device(t.Device)

	out := cli.NewPrinter(w)
	switch do {
	case "take":
		err = take(ctx, out, plc, file)
	case "compare":
		err = compare(ctx, out, plc, file)
	case "restore":
		err = restore(ctx, out, plc, file, running)
	default:
		return fmt.Errorf("-do %s: want take, compare or restore", do)
	}
	// Output that could not be written is an error too.
	return errors.Join(err, out.Err())
}

func take(ctx context.Context, out *cli.Printer, plc *client.Device, file string) error {
	// Without patterns it is every persistent variable. ReadTwice reads all of
	// them again and names those that changed in between.
	s, err := snapshot.Take(ctx, plc, snapshot.Options{By: "examples/snapshot", ReadTwice: true})
	if err != nil {
		return fmt.Errorf("take: %w", err)
	}
	if err := save(s, file); err != nil {
		return err
	}
	out.Printf("%d variables of %s, complete: %v, changing while they were read: %d\n",
		len(s.Variables), s.Device.Name, s.Complete(), len(s.Taken.Changing))
	for _, v := range s.Variables {
		if v.Missing != "" {
			out.Printf("  %s has no value: %s\n", v.Symbol.Name, v.Missing)
			continue
		}
		out.Printf("  %s %s, %d bytes\n", v.Symbol.Name, v.Symbol.Type, len(v.Data))
	}
	return nil
}

// compare takes the same variables again and says which differ. It needs the device
// only for the new values: Diff works on two files as well.
func compare(ctx context.Context, out *cli.Printer, plc *client.Device, file string) error {
	old, err := load(file)
	if err != nil {
		return err
	}
	now, err := snapshot.Take(ctx, plc, snapshot.Options{By: "examples/snapshot"})
	if err != nil {
		return fmt.Errorf("take: %w", err)
	}
	for _, d := range snapshot.Diff(old, now) {
		if d.Status == snapshot.Same {
			continue
		}
		out.Printf("%s %s: %v in the file, %v now\n", d.Name, d.Status, value(old, d.Name, d.Old), value(now, d.Name, d.New))
	}
	return nil
}

func restore(ctx context.Context, out *cli.Printer, plc *client.Device, file string, running bool) error {
	s, err := load(file)
	if err != nil {
		return err
	}
	result, err := s.Restore(ctx, plc, snapshot.RestoreOptions{
		WhileRunning: running,
		// Called once, after every check and before the first write. There is no
		// undo but this file: when it cannot be written, nothing is restored.
		Backup: func(_ context.Context, before *snapshot.Snapshot) error {
			if err := save(before, file+".before"); err != nil {
				return err
			}
			out.Printf("%d values that are replaced: saved\n", len(before.Variables))
			return nil
		},
	})
	problems, stopped := errors.AsType[*snapshot.ProblemsError](err)
	switch {
	case errors.Is(err, snapshot.ErrState):
		out.Println("nothing written: the PLC runs. Stop it, or agree with -running")
		return err
	case stopped:
		// Variables that are gone, read-only or of another type now. Nothing was
		// written; RestoreOptions.Except leaves them out on purpose.
		for _, p := range problems.Problems {
			out.Printf("cannot restore %s: %s %s\n", p.Name, p.Status, p.Detail)
		}
		return err
	case result == nil:
		return fmt.Errorf("restore: %w", err) // nothing was written
	}
	// The result says what happened to each variable, also after an error: a write
	// without an answer is "unknown", and nothing after it was sent.
	for _, wr := range result.Writes {
		out.Printf("%s: %s, %s\n", wr.Name, wr.Outcome, wr.Verification)
	}
	out.Printf("complete: %v\n", result.Complete())
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	if !result.Complete() {
		return errors.New("restore: not every variable is written and verified")
	}
	return nil
}

// value converts the bytes of a variable with the types of its own snapshot.
func value(s *snapshot.Snapshot, name string, data []byte) any {
	for _, v := range s.Variables {
		if v.Symbol.Name == name && data != nil {
			if x, err := s.Types.DecodeSymbol(v.Symbol, data); err == nil {
				return x
			}
		}
	}
	return "no value"
}

// save writes a snapshot for its owner only: it has values of the plant.
func save(s *snapshot.Snapshot, file string) (err error) {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	// The error of Close can be the only sign that the file is not whole.
	defer func() { err = errors.Join(err, f.Close()) }()
	return s.Write(f)
}

// load reads a snapshot. Read checks that it is whole and does not contradict
// itself; nothing in a file proves who made it.
func load(file string) (*snapshot.Snapshot, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	s, err := snapshot.Read(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return s, nil
}
