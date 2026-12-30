// SPDX-License-Identifier: MIT

package transport

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/ams"
)

func frame(t testing.TB, data []byte) []byte {
	t.Helper()
	h := ams.Header{Command: 2, StateFlags: 4, Length: uint32(len(data)), InvokeID: 9}
	return append(h.Append(nil), data...)
}

func TestRoundTrip(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := net.Pipe()
		out, in := NewTCP(a, 10000, time.Second), NewTCP(b, 10000, time.Second)
		big := bytes.Repeat([]byte{7}, 9000) // more than the read buffer
		go func() {
			for _, data := range [][]byte{{1, 2}, big, nil, {3}} {
				if n, err := out.Write(frame(t, data)); err != nil || n != 38+len(data) {
					t.Errorf("wrote %d, %v", n, err)
				}
			}
			_ = out.Close()
		}()
		for i, want := range [][]byte{{1, 2}, nil, {}, {3}} {
			h, err := in.Next()
			if err != nil {
				t.Fatal(err)
			}
			if i == 1 {
				if h.Length != 9000 {
					t.Error(h.Length)
				}
				continue // not read: Next skips it
			}
			if got, err := in.Body(); err != nil || !bytes.Equal(got, want) {
				t.Errorf("frame %d: %x, %v", i, got, err)
			}
		}
		if _, err := in.Next(); !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) { // net.Pipe says either
			t.Error(err)
		}
	})
}

func TestFraming(t *testing.T) {
	good := frame(t, []byte{1})
	head := func(s string) []byte { b, _ := hex.DecodeString(s); return b }
	tooLong := frame(t, nil)
	tooLong[20] = 101
	for name, c := range map[string]struct {
		in   []byte
		want error
	}{
		"reserved bytes":         {append(head("010021000000"), good...), ErrFraming},
		"lengths differ":         {append(head("000022000000"), good...), ErrFraming},
		"shorter than a header":  {append(head("00001f000000"), good...), ErrFraming},
		"over the limit":         {append(head("000085000000"), tooLong...), ErrFraming},
		"ends in the header":     {append(head("000021000000"), good[:9]...), io.ErrUnexpectedEOF},
		"ends in the first word": {[]byte{0}, io.ErrUnexpectedEOF},
	} {
		synctest.Test(t, func(t *testing.T) {
			a, b := net.Pipe()
			go func() { _, _ = a.Write(c.in); time.Sleep(time.Millisecond); _ = a.Close() }()
			if _, err := NewTCP(b, 100, time.Second).Next(); !errors.Is(err, c.want) {
				t.Errorf("%s: %v, want %v", name, err, c.want)
			}
			_ = b.Close()
			time.Sleep(time.Second)
		})
	}
	synctest.Test(t, func(t *testing.T) {
		for _, body := range []bool{true, false} {
			a, b := net.Pipe()
			go func() {
				_, _ = a.Write(append(head("000021000000"), good[:32]...))
				time.Sleep(time.Millisecond)
				_ = a.Close()
			}()
			c := NewTCP(b, 100, time.Second)
			if _, err := c.Next(); err != nil {
				t.Fatal(err)
			}
			read := c.Body
			if !body {
				read = func() ([]byte, error) { _, err := c.Next(); return nil, err }
			}
			if _, err := read(); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Error(err)
			}
		}
	})
}

func TestTimeouts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := net.Pipe()
		c := NewTCP(b, 100, time.Second)
		go func() {
			time.Sleep(time.Hour) // waiting for a frame has no limit
			_, _ = a.Write([]byte{0, 0})
		}()
		start := time.Now()
		if _, err := c.Next(); !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != time.Hour+time.Second {
			t.Errorf("%v after %v", err, time.Since(start))
		}
		if n, err := c.Write(frame(t, nil)); !errors.Is(err, os.ErrDeadlineExceeded) || n != 0 {
			t.Errorf("wrote %d, %v", n, err)
		}
		if n, err := c.Write(frame(t, make([]byte, 101))); !errors.Is(err, ErrFraming) || n != 0 {
			t.Errorf("wrote %d, %v", n, err)
		}
		_ = c.Close()
		for _, err := range []error{func() error { _, err := c.Next(); return err }(), func() error { _, err := c.Write(frame(t, nil)); return err }()} {
			if !errors.Is(err, io.ErrClosedPipe) {
				t.Error(err)
			}
		}
	})
}

// Without the header of AMS/TCP only the AMS header says where a frame ends. Frames
// can come in pieces, and several at a time.
func TestBare(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stream := append(append(frame(t, []byte{1, 2}), frame(t, nil)...), frame(t, []byte{3})...)
		for _, size := range []int{1, 7, len(stream)} {
			a, b := net.Pipe()
			go func() {
				for rest := stream; len(rest) > 0; rest = rest[min(size, len(rest)):] {
					_, _ = a.Write(rest[:min(size, len(rest))])
				}
			}()
			in := NewBare(b, 100, time.Second)
			for _, want := range [][]byte{{1, 2}, {}, {3}} {
				if _, err := in.Next(); err != nil {
					t.Fatal(err)
				}
				if got, err := in.Body(); err != nil || !bytes.Equal(got, want) {
					t.Errorf("pieces of %d: %x, %v, want %x", size, got, err, want)
				}
			}
			go func() { _, _ = in.Write(frame(t, []byte{9})) }()
			got := make([]byte, 33)
			if _, err := io.ReadFull(a, got); err != nil || !bytes.Equal(got, frame(t, []byte{9})) {
				t.Errorf("%x, %v", got, err)
			}
			if n, err := in.Write(frame(t, make([]byte, 101))); !errors.Is(err, ErrFraming) || n != 0 {
				t.Errorf("wrote %d, %v", n, err)
			}
			tooLong := frame(t, nil)
			tooLong[20] = 101
			go func() { _, _ = a.Write(tooLong) }()
			if _, err := in.Next(); !errors.Is(err, ErrFraming) {
				t.Errorf("over the limit: %v", err)
			}
		}
	})
}

func TestWriteCut(t *testing.T) {
	a, b := net.Pipe()
	sent := frame(t, []byte{1, 2})
	for bare, c := range map[bool]*TCP{false: NewTCP(a, 100, time.Second), true: NewBare(a, 100, time.Second)} {
		want := sent
		if !bare {
			want = append([]byte{0, 0, byte(len(sent)), 0, 0, 0}, sent...)
		}
		want = want[:len(want)/2]
		go func() { _ = c.WriteCut(sent) }()
		got := make([]byte, 100)
		if n, err := b.Read(got); err != nil || !bytes.Equal(got[:n], want) {
			t.Errorf("% x, %v, want % x", got[:n], err, want)
		}
	}
	_ = a.Close()
	if err := NewTCP(a, 100, time.Second).WriteCut(sent); err == nil {
		t.Error("a closed connection took it")
	}
}

// slow is a connection that takes a second to close.
type slow struct{}

func (slow) Close() error { time.Sleep(time.Second); return io.ErrClosedPipe }

func TestCloseContext(t *testing.T) {
	for name, tt := range map[string]struct {
		c      io.Closer
		within time.Duration // of the context
		took   time.Duration
		want   error
	}{
		"at once":              {io.NopCloser(nil), time.Minute, 0, nil},
		"at once, and no time": {io.NopCloser(nil), 0, 0, nil},
		"in time":              {slow{}, time.Minute, time.Second, io.ErrClosedPipe},
		"just after":           {slow{}, 900 * time.Millisecond, time.Second, io.ErrClosedPipe},
		"not in time":          {slow{}, 300 * time.Millisecond, 500 * time.Millisecond, ErrClosing},
		"not in time, and why": {slow{}, 0, closePatience, context.DeadlineExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), tt.within)
				defer cancel()
				start := time.Now()
				if err := CloseContext(ctx, tt.c); !errors.Is(err, tt.want) || time.Since(start) != tt.took {
					t.Errorf("%v after %v", err, time.Since(start))
				}
				time.Sleep(time.Second)
			})
		})
	}
}

// broken is a connection whose Close does not return after a time.
type broken struct {
	after time.Duration
	with  any // of the panic; nil ends the goroutine
}

func (b broken) Close() error {
	time.Sleep(b.after)
	if b.with != nil {
		panic(b.with)
	}
	runtime.Goexit()
	return nil
}

// The caller gets what the Close did, as without a context, while it waits. After that
// the end of the Close is nobody's.
func TestCloseContextThatDoesNotReturn(t *testing.T) {
	for _, with := range []any{"a panic", nil} {
		for _, after := range []time.Duration{0, time.Second} {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
				defer cancel()
				var err error
				var got any
				returned := false
				ended := make(chan struct{})
				go func() {
					defer close(ended)
					defer func() { got = recover() }()
					err = CloseContext(ctx, broken{after, with})
					returned = true
				}()
				<-ended
				if late := after > 0; returned != late || errors.Is(err, ErrClosing) != late || !late && got != with {
					t.Errorf("%v after %v: returned %t, %v, %v", with, after, returned, err, got)
				}
				time.Sleep(time.Minute)
			})
		}
	}
}

type script struct {
	net.Conn
	io.Reader
}

func (s script) Read(b []byte) (int, error)    { return s.Reader.Read(b) }
func (script) SetReadDeadline(time.Time) error { return nil }

// A length that is not backed by data must not be allocated: the limit is
// checked in Next, and Body reads what Next accepted.
func FuzzNext(f *testing.F) {
	f.Add(append([]byte{0, 0, 33, 0, 0, 0}, frame(f, []byte{1})...))
	f.Add([]byte(strings.Repeat("\xff", 38)))
	f.Fuzz(func(t *testing.T, b []byte) {
		c := NewTCP(script{Reader: bytes.NewReader(b)}, 1000, time.Second)
		for {
			h, err := c.Next()
			if err != nil {
				return
			}
			if h.Length > 1000 {
				t.Fatal("over the limit")
			}
			if h.InvokeID%2 == 0 {
				if body, err := c.Body(); err == nil && len(body) != int(h.Length) {
					t.Fatal("wrong length")
				}
			}
		}
	})
}

// lingers is a connection that ends at once when it is closed, while the first Close takes
// five seconds to return and the ones after it no time, as with crypto/tls.
type lingers struct {
	net.Conn
	closed *atomic.Bool
	fail   func() // at the end of the first Close
}

func (l lingers) Close() error {
	if l.closed.Swap(true) {
		return net.ErrClosed
	}
	time.Sleep(5 * time.Second)
	l.fail()
	return nil
}

// Every Close returns after the first one, in which the connection ends, also when that
// one does not return as it should.
func TestCloseWaitsForTheFirst(t *testing.T) {
	for name, fail := range map[string]func(){
		"returns":            func() {},
		"panics":             func() { panic("of the connection") },
		"ends its goroutine": runtime.Goexit,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := NewTCP(lingers{nil, new(atomic.Bool), fail}, 1000, time.Second)
				start := time.Now()
				go func() {
					defer func() { _ = recover() }()
					_ = c.Close()
				}()
				synctest.Wait()
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				if err := c.CloseContext(ctx); !errors.Is(err, ErrClosing) || time.Since(start) != time.Second+closePatience {
					t.Errorf("with a context: %v after %v", err, time.Since(start))
				}
				for range 2 {
					if err := c.Close(); !errors.Is(err, net.ErrClosed) || time.Since(start) != 5*time.Second {
						t.Errorf("%v after %v", err, time.Since(start))
					}
				}
				synctest.Wait() // the other calls return at the same time
				if c.Closing() {
					t.Error("closing after every Close has returned")
				}
			})
		})
	}
}
