// SPDX-License-Identifier: MIT

// Command gen writes the Go code for a TwinCAT project: go generate runs it in the
// directory above. The code is made from the .tmc file alone, and the same file gives the
// same code.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/otfabric/go-ads/tmc"
	"github.com/otfabric/go-ads/tmcgen"
)

func main() {
	in := flag.String("in", "", ".tmc file")
	out := flag.String("out", "", "Go file to write")
	name := flag.String("package", "plc", "name of the package")
	flag.Parse()
	if err := run(*in, *out, *name); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

func run(in, out, name string) error {
	b, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	project, err := tmc.Parse(b, tmc.Options{})
	if err != nil {
		return fmt.Errorf("%s: %w", in, err)
	}
	code, err := tmcgen.Generate(project, tmcgen.Options{Package: name})
	if err != nil {
		return err
	}
	for _, o := range code.Omitted { // a program cannot use these
		fmt.Fprintf(os.Stderr, "gen: left out: %s: %v\n", o.Name, o.Err)
	}
	return os.WriteFile(out, code.Source, 0o644) //nolint:gosec // source code
}
