// SPDX-License-Identifier: MIT

// Command bootproject keeps the boot directory of a TwinCAT device in an archive,
// compares the archive with the device, and puts it back.
//
//	bootproject -do backup -file boot.zip
//	bootproject -do compare -file boot.zip
//	bootproject -do restore -file boot.zip -yes [-not-in-config]
//
// A restore replaces the program that the machine runs after its next start. It is
// not atomic, starts and stops nothing, and deletes no file. The files that it
// replaces go to a second archive first. It talks to the system service of the device,
// AMS port 10000, which also has the registry and can start programs: a route for
// that port is a route for all of the device.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/otfabric/go-ads/bootproject"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/examples/internal/cli"
	"github.com/otfabric/go-ads/internal/simplc"
)

func main() {
	do := flag.String("do", "backup", "backup, compare or restore")
	file := flag.String("file", "boot.zip", "file of the archive")
	yes := flag.Bool("yes", false, "restore: agree that the device gets another program at its next start")
	notInConfig := flag.Bool("not-in-config", false, "restore also while TwinCAT is not in Config: it can then write its own files over those that were restored")

	// Without -address: a simulated device with a boot directory of its own, which
	// is removed at the end.
	start := func() (*simplc.PLC, error) { return simplc.StartSystem("") }
	cli.MainWith(start, simplc.System, func(ctx context.Context, w io.Writer, t simplc.Target) error {
		return run(ctx, w, t, *do, *file, *yes, *notInConfig)
	})
}

func run(ctx context.Context, w io.Writer, t simplc.Target, do, file string, yes, notInConfig bool) error {
	// Files are read and written in blocks, one request each.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	c, err := t.Dial(ctx)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = c.Close() }()
	system := c.SystemService(t.Device.NetID)

	out := cli.NewPrinter(w)
	switch do {
	case "backup":
		err = backup(ctx, out, system, file)
	case "compare":
		err = compare(ctx, out, system, file)
	case "restore":
		if !yes {
			return errors.New("a restore replaces the program that the device runs after its next start: agree with -yes")
		}
		err = restore(ctx, out, system, file, notInConfig)
	default:
		return fmt.Errorf("-do %s: want backup, compare or restore", do)
	}
	// Output that could not be written is an error too: a report of a restore
	// that nobody could read is no success.
	return errors.Join(err, out.Err())
}

func backup(ctx context.Context, out *cli.Printer, system *client.SystemService, file string) error {
	a, err := bootproject.Backup(ctx, system, bootproject.Options{By: "examples/bootproject"})
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	if err := save(a, file); err != nil {
		return err
	}
	// Not complete: a file could not be read, or changed while it was read. The
	// archive names it, and has no content for it.
	out.Printf("%d files of %s, complete: %v, changed meanwhile: %d\n", len(a.Files), a.Device.NetID, a.Complete(), len(a.Taken.Changed))
	for _, f := range a.Files {
		if f.Missing != "" {
			out.Printf("  %s has no content: %s\n", f.Path, f.Missing)
			continue
		}
		out.Printf("  %s, %d bytes, sha256 %x\n", f.Path, len(f.Data), f.SHA256[:4])
	}
	return nil
}

// compare reads every file of the device again and compares the content. It writes
// nothing. bootproject.Diff does the same for two archives, without a device.
func compare(ctx context.Context, out *cli.Printer, system *client.SystemService, file string) error {
	a, err := load(file)
	if err != nil {
		return err
	}
	plan, err := a.Validate(ctx, system, nil)
	if err != nil {
		return fmt.Errorf("compare: %w", err)
	}
	same := 0
	for _, f := range plan.Files {
		if f.Status == bootproject.Same {
			same++
			continue
		}
		out.Printf("%s: %s, %d bytes in the archive, %d on the device\n", f.Path, f.Status, f.Old.Size, f.New.Size)
	}
	out.Printf("%d files are the same; TwinCAT is in %v\n", same, plan.State.ADS)
	for _, p := range plan.Problems() {
		out.Printf("a restore would stop at %s: %s %s\n", p.Path, p.Status, p.Detail)
	}
	return nil
}

func restore(ctx context.Context, out *cli.Printer, system *client.SystemService, file string, notInConfig bool) error {
	a, err := load(file)
	if err != nil {
		return err
	}
	result, err := a.Restore(ctx, system, bootproject.RestoreOptions{
		NotInConfig: notInConfig,
		// Called once, after every check and before the first change, with the
		// files that are about to be replaced. There is no other undo.
		Backup: func(_ context.Context, before *bootproject.Archive) error {
			if err := save(before, file+".before.zip"); err != nil {
				return err
			}
			out.Printf("%d files that are replaced: saved\n", len(before.Files))
			return nil
		},
	})
	problems, stopped := errors.AsType[*bootproject.ProblemsError](err)
	switch {
	case errors.Is(err, bootproject.ErrState) && result == nil:
		out.Println("nothing written: TwinCAT is not in Config. Switch it, or agree with -not-in-config")
		return err
	case stopped:
		for _, p := range problems.Problems {
			out.Printf("cannot restore %s: %s %s\n", p.Path, p.Status, p.Detail)
		}
		return err
	case result == nil:
		return fmt.Errorf("restore: %w", err) // nothing on the device was changed
	}
	// With a result, something may have been written, also when err is not nil.
	// A write that is "unknown" or "not verified" needs a look at the device:
	// nothing was sent twice, and nothing after it was sent.
	for _, wr := range result.Writes {
		out.Printf("%s: %s\n", wr.Path, wr.Outcome)
		if wr.Temporary != "" {
			out.Printf("  a temporary file may be left: %s\n", wr.Temporary)
		}
	}
	out.Printf("complete: %v\n", result.Complete())
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	if !result.Complete() {
		// The directory has files of two projects now.
		return errors.New("restore: not complete: do not start TwinCAT before the directory is repaired")
	}
	return nil
}

// save writes an archive for its owner only: it has the program of the machine.
func save(a *bootproject.Archive, file string) (err error) {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	return a.Write(f)
}

// load reads an archive, which is kept in memory. Read checks that it is whole;
// nothing in a file proves who made it.
func load(file string) (*bootproject.Archive, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	a, err := bootproject.Read(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return a, nil
}
