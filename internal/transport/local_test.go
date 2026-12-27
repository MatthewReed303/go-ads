// SPDX-License-Identifier: MIT

package transport

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/ams"
)

func bytesOf(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The frames are those that the router of Beckhoff's .NET packages sent, with another
// address.
func TestRegister(t *testing.T) {
	for name, c := range map[string]struct {
		port   uint16
		answer string
		want   error // nil: a framing error with text
		addr   ams.Addr
	}{
		"any port":              {0, "001008000000" + "c00002010101" + "0080", nil, ams.Addr{NetID: ams.NetID{192, 0, 2, 1, 1, 1}, Port: 32768}},
		"a port":                {851, "001008000000" + "c00002010101" + "5303", nil, ams.Addr{NetID: ams.NetID{192, 0, 2, 1, 1, 1}, Port: 851}},
		"a note before":         {0, "011004000000" + "01000000" + "001008000000" + "c00002010101" + "0080", nil, ams.Addr{NetID: ams.NetID{192, 0, 2, 1, 1, 1}, Port: 32768}},
		"taken":                 {851, "001008000000" + "0000000000000000", ErrPortRefused, ams.Addr{}},
		"another port":          {851, "001008000000" + "c00002010101" + "0080", ErrFraming, ams.Addr{}},
		"no port":               {0, "001008000000" + "c00002010101" + "0000", ErrFraming, ams.Addr{}},
		"no NetID":              {0, "001008000000" + "000000000000" + "0080", ErrFraming, ams.Addr{}},
		"short":                 {0, "001007000000" + "c0000201010100", ErrFraming, ams.Addr{}},
		"long":                  {0, "001041000000", ErrFraming, ams.Addr{}},
		"ends in the header":    {0, "0010080000", io.ErrUnexpectedEOF, ams.Addr{}},
		"ends in the kind":      {0, "00", io.ErrUnexpectedEOF, ams.Addr{}},
		"ends in the answer":    {0, "001008000000" + "c000", io.ErrUnexpectedEOF, ams.Addr{}},
		"another frame":         {0, "021006000000" + "c00002010101", ErrFraming, ams.Addr{}},
		"the router stops":      {0, "011004000000" + "00000000", ErrRouterStopped, ams.Addr{}},
		"the router is removed": {0, "011004000000" + "02000000", ErrRouterStopped, ams.Addr{}},
		"a short note":          {0, "011002000000" + "0000", ErrFraming, ams.Addr{}},
		"a command":             {0, "000020000000" + "c000020101010080" + "c000020101015303" + "0400050000000000" + "0000000000000000", ErrFraming, ams.Addr{}},
	} {
		synctest.Test(t, func(t *testing.T) {
			a, b := net.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				asked := make([]byte, 8)
				if _, err := io.ReadFull(b, asked); err != nil || asked[0] != 0 || asked[1] != 0x10 || asked[2] != 2 || uint16(asked[6])|uint16(asked[7])<<8 != c.port {
					t.Errorf("%s: %x, %v", name, asked, err)
				}
				_, _ = b.Write(bytesOf(t, c.answer))
				time.Sleep(time.Millisecond)
				_ = b.Close()
			}()
			_, addr, err := Register(t.Context(), a, c.port, 100, time.Second)
			if !errors.Is(err, c.want) || c.want == nil && addr != c.addr {
				t.Errorf("%s: %s, %v", name, addr, err)
			}
			if _, open := a.Read(make([]byte, 1)); err != nil && !errors.Is(open, io.ErrClosedPipe) {
				t.Errorf("%s: still open", name)
			}
			_ = a.Close()
			<-done
		})
	}
}

// A router that says nothing, or does not read, holds up nobody.
func TestRegisterTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, reads := range []bool{true, false} {
			a, b := net.Pipe()
			if reads {
				go func() { _, _ = io.Copy(io.Discard, b) }() // ends with a
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			start := time.Now()
			if _, _, err := Register(ctx, a, 0, 100, time.Minute); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Second {
				t.Errorf("%v after %v", err, time.Since(start))
			}
			cancel()
			_ = b.Close()
		}
	})
}

func TestWriteControlClosed(t *testing.T) {
	a, b := net.Pipe()
	_, _ = a.Close(), b.Close()
	if err := NewTCP(a, 100, time.Second).WriteControl(1, nil); err == nil {
		t.Error("written")
	}
}

// lastMoment is a connection over which the answer comes just when the time is up.
type lastMoment struct {
	net.Conn
	answer []byte
	cancel context.CancelFunc
	closed chan struct{}
	once   sync.Once
}

func (c *lastMoment) Write(b []byte) (int, error)      { return len(b), nil }
func (c *lastMoment) SetReadDeadline(time.Time) error  { return nil }
func (c *lastMoment) SetWriteDeadline(time.Time) error { return nil }
func (c *lastMoment) Close() error                     { c.once.Do(func() { close(c.closed) }); return nil }
func (c *lastMoment) Read(b []byte) (int, error) {
	if len(c.answer) <= len(b) {
		c.cancel()
		<-c.closed
	}
	n := copy(b, c.answer)
	c.answer = c.answer[n:]
	return n, nil
}

func TestRegisterAtTheEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	c := &lastMoment{answer: bytesOf(t, "001008000000"+"c00002010101"+"0080"), cancel: cancel, closed: make(chan struct{})}
	if _, _, err := Register(ctx, c, 0, 100, time.Second); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}
