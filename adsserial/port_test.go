// SPDX-License-Identifier: MIT

//go:build linux || darwin

package adsserial

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
	"github.com/otfabric/go-serial"
)

// A client on a serial port of the system, which here is a pseudo-terminal.
func TestPort(t *testing.T) {
	master, path, err := openPTY()
	works(t, "pseudo-terminal", err)
	first := true
	ln, err := Listen(t.Context(), func(context.Context) (io.ReadWriteCloser, error) {
		if !first {
			return nil, errBroken
		}
		first = false
		return master, nil
	}, Config{}, clientID)
	works(t, "listen", err)
	s, err := server.New(ams.Addr{NetID: deviceID, Port: 851}, server.WithPeer(clientID))
	works(t, "server", err)
	works(t, "symbol", s.AddSymbol(server.Symbol{Name: "Main.x", Type: "INT", Writable: true}))

	cfg := serial.Config{Address: path, BaudRate: serial.Baud38400, Timeout: 20 * time.Millisecond}
	c, err := Dial(t.Context(), Port(cfg), Config{}, local)
	works(t, "dial", err)
	served := make(chan error, 1)
	go func() { served <- s.Serve(ln) }()
	d := c.Device(ams.Addr{NetID: deviceID, Port: 851})
	works(t, "write", client.Write(t.Context(), d, "Main.x", int16(-2)))
	time.Sleep(3 * cfg.Timeout) // a Read runs out of time
	if v, err := client.Read[int16](t.Context(), d, "Main.x"); err != nil || v != -2 {
		t.Error(v, err)
	}
	if _, err := Port(serial.Config{Address: path + "-none"})(t.Context()); err == nil {
		t.Error("a port that is not there was opened")
	}
	// The client first: on macOS that is what ends a Read of the other side.
	works(t, "close", c.Close())
	works(t, "close the server", s.Close())
	if err := <-served; !errors.Is(err, server.ErrClosed) {
		t.Error(err)
	}
}

func TestPatience(t *testing.T) {
	for baud, want := range map[serial.BaudRate]time.Duration{0: 1157500 * time.Microsecond, 9600: 1157500 * time.Microsecond, 1200: 5760 * time.Millisecond, 115200: 554791666} {
		if got := patience(baud); got != want {
			t.Errorf("%d baud: %v, want %v", baud, got, want)
		}
	}
}
