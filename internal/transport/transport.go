// SPDX-License-Identifier: MIT

// Package transport carries AMS frames. [Conn] is what a client and a server
// need of a transport; [TCP] is AMS/TCP. See docs/adr/0001.
package transport

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-ads/ams"
)

// ErrFraming reports that the end of a frame is unknown, so that nothing
// after it can be read. The connection must be closed.
var ErrFraming = errors.New("ads: invalid AMS framing")

// Conn carries whole AMS frames. One goroutine reads and one writes; Close is
// safe from any goroutine, more than once, and ends both.
type Conn interface {
	// Next waits for a frame and returns its header, whose Length is within
	// the limit of the connection. It skips an unread body of the last frame.
	Next() (ams.Header, error)
	// Body reads the data of the frame of the last Next into a buffer of its
	// own, which the caller owns.
	Body() ([]byte, error)
	// Read reads the next part of that data into p, for a caller that does
	// not want to keep it. It returns io.EOF behind the last byte.
	Read(p []byte) (int, error)
	// Write sends one frame, header included. It does not keep it. With an
	// error, n says how many bytes may have left.
	Write(frame []byte) (n int, err error)
	// Close ends the connection. It returns after the first Close has returned, which is
	// the one in which the connection ends.
	Close() error
	// CloseContext is Close for an orderly end that has until ctx ends; see [CloseContext].
	CloseContext(ctx context.Context) error
	// Closing reports whether a Close has not returned. It says nothing of a connection
	// that has a CloseContext of its own.
	Closing() bool
	// MaxData is how many bytes a frame can have after its header.
	MaxData() int
}

const (
	tcpHeaderLen = 6
	// readBuffer is below any useful frame limit; larger frames are read past it.
	readBuffer = 4096
)

// TCP is a [Conn] on a TCP connection, or on TLS.
type TCP struct {
	head    int // bytes before the AMS header
	conn    net.Conn
	r       *bufio.Reader
	max     uint32
	timeout time.Duration
	left    uint32 // unread bytes of the body
	control func(kind uint16, data []byte) error
	closing atomic.Int32  // calls of Close that have not returned
	begun   atomic.Bool   // there was a Close
	ended   chan struct{} // closed when the first one has returned
}

// NewTCP returns a [Conn] on c. A frame with more than maxData bytes after its
// header is a framing error. A frame, once begun, has to arrive within
// timeout, and one to send has to leave within it; waiting for a frame to
// begin has no limit.
func NewTCP(c net.Conn, maxData uint32, timeout time.Duration) *TCP {
	return &TCP{head: tcpHeaderLen, conn: c, r: bufio.NewReaderSize(c, readBuffer), max: maxData, timeout: timeout, ended: make(chan struct{})}
}

// NewBare is NewTCP for frames without the AMS/TCP header, as Secure ADS has them:
// only the AMS header says how long a frame is.
func NewBare(c net.Conn, maxData uint32, timeout time.Duration) *TCP {
	t := NewTCP(c, maxData, timeout)
	t.head = 0
	return t
}

// Next implements [Conn].
func (t *TCP) Next() (ams.Header, error) {
	if t.left > 0 {
		if _, err := io.CopyN(io.Discard, t.r, int64(t.left)); err != nil {
			return ams.Header{}, truncated(err)
		}
		t.left = 0
	}
	for {
		if err := t.conn.SetReadDeadline(time.Time{}); err != nil {
			return ams.Header{}, err
		}
		if _, err := t.r.Peek(1); err != nil {
			return ams.Header{}, err
		}
		if err := t.conn.SetReadDeadline(time.Now().Add(t.timeout)); err != nil {
			return ams.Header{}, err
		}
		if t.control == nil {
			break
		}
		kind, err := t.r.Peek(2)
		if err != nil {
			return ams.Header{}, truncated(err)
		}
		if kind[0]|kind[1] == 0 {
			break
		}
		if err := t.controlFrame(); err != nil {
			return ams.Header{}, err
		}
	}
	var room [tcpHeaderLen + ams.HeaderLen]byte
	b := room[:t.head+ams.HeaderLen]
	if _, err := io.ReadFull(t.r, b); err != nil {
		return ams.Header{}, truncated(err)
	}
	if kind := binary.LittleEndian.Uint16(b); t.head > 0 && kind != 0 {
		return ams.Header{}, fmt.Errorf("%w: AMS/TCP header starts with %#x, want 0", ErrFraming, kind)
	}
	h, err := ams.ParseHeader(b[t.head:])
	if err != nil {
		return ams.Header{}, err
	}
	if n := binary.LittleEndian.Uint32(b[2:]); t.head > 0 && uint64(n) != ams.HeaderLen+uint64(h.Length) {
		return ams.Header{}, fmt.Errorf("%w: AMS/TCP length %d, AMS length %d", ErrFraming, n, h.Length)
	}
	if h.Length > t.max {
		return ams.Header{}, fmt.Errorf("%w: %d bytes of data, the limit is %d", ErrFraming, h.Length, t.max)
	}
	t.left = h.Length
	return h, nil
}

// Body implements [Conn].
func (t *TCP) Body() ([]byte, error) {
	b := make([]byte, t.left)
	if _, err := io.ReadFull(t.r, b); err != nil {
		return nil, truncated(err)
	}
	t.left = 0
	return b, nil
}

// Read implements [Conn].
func (t *TCP) Read(p []byte) (int, error) {
	if t.left == 0 {
		return 0, io.EOF
	}
	n, err := t.r.Read(p[:min(uint64(len(p)), uint64(t.left))])
	t.left -= uint32(n)
	return n, truncated(err)
}

func readFull(r io.Reader, b []byte) (int, error) {
	n, err := io.ReadFull(r, b)
	return n, truncated(err)
}

// truncated turns the end of the stream inside a frame into an error.
func truncated(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// Write implements [Conn]. The AMS/TCP header counts.
func (t *TCP) Write(frame []byte) (int, error) {
	if uint64(len(frame)) > ams.HeaderLen+uint64(t.max) {
		return 0, fmt.Errorf("%w: frame of %d bytes is over the limit", ErrFraming, len(frame))
	}
	if err := t.conn.SetWriteDeadline(time.Now().Add(t.timeout)); err != nil {
		return 0, err
	}
	if t.head == 0 {
		return t.conn.Write(frame)
	}
	var head [tcpHeaderLen]byte
	binary.LittleEndian.PutUint32(head[2:], uint32(len(frame)))
	buffers := net.Buffers{head[:], frame} // one system call on TCP, and no copy
	n, err := buffers.WriteTo(t.conn)
	return int(n), err
}

// WriteCut sends the first half of a frame, as a connection that breaks does.
func (t *TCP) WriteCut(frame []byte) error {
	b := make([]byte, t.head, t.head+len(frame))
	if t.head > 0 {
		binary.LittleEndian.PutUint32(b[2:], uint32(len(frame)))
	}
	if err := t.conn.SetWriteDeadline(time.Now().Add(t.timeout)); err != nil {
		return err
	}
	b = append(b, frame...)
	_, err := t.conn.Write(b[:len(b)/2])
	return err
}

// MaxData implements [Conn].
func (t *TCP) MaxData() int { return int(t.max) }

// Close implements [Conn].
func (t *TCP) Close() error { return ending{t}.Close() }

// Closing implements [Conn].
func (t *TCP) Closing() bool { return t.closing.Load() > 0 }

// ending is the end of a TCP, which counts the calls that go on.
type ending struct{ t *TCP }

// Close closes the connection below. That can take long, as with crypto/tls and a peer that
// reads nothing, and the next Close of the same connection returns at once: so each of
// them waits for the first.
func (e ending) Close() error {
	if _, ok := e.t.conn.(contextCloser); !ok {
		e.t.closing.Add(1)
		defer e.t.closing.Add(-1)
	}
	if e.t.begun.CompareAndSwap(false, true) {
		defer close(e.t.ended)
		return e.t.conn.Close()
	}
	err := e.t.conn.Close()
	<-e.t.ended
	return err
}

type contextCloser interface{ CloseContext(context.Context) error }

// CloseContext is Close for an orderly end that has until ctx ends: a connection that
// waits for application code when it closes, as that of package adsmqtt does, waits no
// longer than that.
func (t *TCP) CloseContext(ctx context.Context) error {
	if c, ok := t.conn.(contextCloser); ok && ctx != nil {
		return c.CloseContext(ctx)
	}
	return CloseContext(ctx, ending{t})
}

// ErrClosing says that the Close of a connection has not returned in the time that it had.
var ErrClosing = errors.New("the connection is still closing")

// closePatience is what a Close has after its context ended: most return at once, and
// are no error then.
const closePatience = 200 * time.Millisecond

// CloseContext closes c, with its CloseContext if it has one. Without one its Close can
// take any time, as that of a serial line or of crypto/tls with a peer that reads
// nothing: it goes on by itself then, and the error is [ErrClosing] with that of ctx. A
// Close that panics or ends its goroutine does so to the caller while that waits, and to
// nobody later.
func CloseContext(ctx context.Context, c io.Closer) error {
	if ctx == nil {
		return c.Close()
	}
	if within, ok := c.(contextCloser); ok {
		return within.CloseContext(ctx)
	}
	closed := make(chan closeEnd, 1)
	go func() {
		var end closeEnd
		defer func() {
			end.panicked = recover()
			closed <- end
		}()
		end.err = c.Close()
		end.returned = true
	}()
	select {
	case end := <-closed:
		return end.of()
	case <-ctx.Done():
	}
	select {
	case end := <-closed:
		return end.of()
	case <-time.After(closePatience):
		return fmt.Errorf("%w: %w", ErrClosing, ctx.Err())
	}
}

// closeEnd is how a Close ended.
type closeEnd struct {
	err      error
	returned bool
	panicked any // with !returned; nil then is runtime.Goexit
}

// of ends the caller as the Close ended.
func (e closeEnd) of() error {
	if !e.returned {
		if e.panicked != nil {
			panic(e.panicked)
		}
		runtime.Goexit()
	}
	return e.err
}
