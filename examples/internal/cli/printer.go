// SPDX-License-Identifier: MIT

package cli

import (
	"fmt"
	"io"
	"sync"
)

// Printer writes the output of an example. It keeps the first error of the writer,
// such as a closed pipe, and writes nothing after it: return Err at the end of the
// program, so that output that was lost is not a success. Any number of goroutines
// may use it, and each call writes whole lines.
type Printer struct {
	mu  sync.Mutex
	w   io.Writer
	err error
}

// NewPrinter returns a Printer for w.
func NewPrinter(w io.Writer) *Printer { return &Printer{w: w} }

// Printf formats as fmt.Printf does.
func (p *Printer) Printf(format string, args ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err == nil {
		_, p.err = fmt.Fprintf(p.w, format, args...)
	}
}

// Println formats as fmt.Println does.
func (p *Printer) Println(args ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err == nil {
		_, p.err = fmt.Fprintln(p.w, args...)
	}
}

// Write lets a Printer be the writer of a text/tabwriter.
func (p *Printer) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return 0, p.err
	}
	n, err := p.w.Write(b)
	p.err = err
	return n, err
}

// Err returns the first error of the writer.
func (p *Printer) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}
