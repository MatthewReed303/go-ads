// SPDX-License-Identifier: MIT

// Command pki makes a certificate and a key for Secure ADS, and prints the
// fingerprint that the other side needs:
//
//	pki -name gateway -dir pki
//
// The certificate signed itself, so its fingerprint is all that identifies it. Give
// the fingerprint to the other side over a channel that you trust. The key stays on
// this machine: whoever has it is this client or this device.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/otfabric/go-ads/examples/internal/pki"
)

func main() {
	name := flag.String("name", "client", "common name of the certificate, and the name of the two files")
	dir := flag.String("dir", "pki", "directory for the files")
	days := flag.Int("days", 365, "how long the certificate is valid")
	flag.Parse()
	if err := run(context.Background(), os.Stdout, *dir, *name, time.Duration(*days)*24*time.Hour); err != nil {
		fmt.Fprintln(os.Stderr, "pki:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, w io.Writer, dir, name string, valid time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fingerprint, err := pki.Create(dir, name, valid)
	if err != nil {
		return err
	}
	// A certificate that has run out is refused: put a date in the calendar.
	_, err = fmt.Fprintf(w, "%s.crt and %s.key in %s, valid for %d days\nfingerprint: %v\n", name, name, dir, int(valid.Hours()/24), fingerprint)
	return err
}
