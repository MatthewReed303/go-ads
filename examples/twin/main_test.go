// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/examples/internal/extest"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/twin"
)

const want = `10s: level 76.0 %, state 1
20s: level 76.0 %, state 2
20s: Drain is refused: busy
30s: Drain returns true
50s: a write got no answer, and was done: 101
0s: after a restart: 101
`

func TestRun(t *testing.T) {
	leakcheck.Check(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(t.Context(), &out, ln, false); err != nil {
		t.Fatal(err)
	}
	extest.Equal(t, out.String(), want)
}

// With -serve any client can use the PLC, until the program is interrupted.
func TestServe(t *testing.T) {
	leakcheck.Check(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, interrupt := context.WithCancel(t.Context())
	defer interrupt()
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- run(ctx, w, ln, true); _ = w.Close() }()
	line := make([]byte, 100)
	n, err := r.Read(line)
	if err != nil || !strings.HasPrefix(string(line[:n]), "serving 127.0.0.1.1.1:851 on ") {
		t.Fatalf("%q %v", line[:n], err)
	}
	c, err := client.Dial(ctx, ln.Addr().String(), client.WithLocalAddr(local))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if v, err := client.Read[string](ctx, c.Device(twin.DefaultAddr), "Main.stSettings.sName"); err != nil || v != "Demo tank" {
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
