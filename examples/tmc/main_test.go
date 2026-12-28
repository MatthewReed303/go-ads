// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/examples/internal/extest"
	"github.com/otfabric/go-ads/internal/leakcheck"
)

const want = `module Samples: 20 types, 56 symbols, pointers of 8 bytes
types without a layout: [ITComObjectServer]
left out, no size in the file: MAIN.PLCVar4 PLCStruct
a client finds 55 symbols
Global_Version.stLibVersion_Tc2_Standard ST_LibVersion: map[iBuild:0 iMajor:0 iMinor:0 iRevision:0 nFlags:0 sVersion:]
`

var file = filepath.Join("..", "..", "tmc", "testdata", "beckhoff_java-sample.tmc")

func TestRun(t *testing.T) {
	leakcheck.Check(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(t.Context(), &out, file, ln, false); err != nil {
		t.Fatal(err)
	}
	extest.Equal(t, out.String(), want)
}

// With -serve another client can use the device, until the program is interrupted.
func TestServe(t *testing.T) {
	leakcheck.Check(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, interrupt := context.WithCancel(t.Context())
	defer interrupt()
	out := &until{text: "serving", seen: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- run(ctx, out, file, ln, true) }()
	select {
	case <-out.seen:
	case err := <-done:
		t.Fatal(err)
	}

	c, err := client.Dial(ctx, ln.Addr().String(), client.WithLocalAddr(local))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	plc := c.Device(device)
	if err := client.Write[int16](ctx, plc, "PLCStruct.intVal", 7); err != nil {
		t.Fatal(err)
	}
	if v, err := client.Read[int16](ctx, plc, "PLCStruct.intVal"); err != nil || v != 7 {
		t.Fatal(v, err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	interrupt()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// until tells when a text was written.
type until struct {
	mu   sync.Mutex
	buf  strings.Builder
	text string
	seen chan struct{}
	once sync.Once
}

func (u *until) Write(p []byte) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.buf.Write(p)
	if strings.Contains(u.buf.String(), u.text) {
		u.once.Do(func() { close(u.seen) })
	}
	return len(p), nil
}
