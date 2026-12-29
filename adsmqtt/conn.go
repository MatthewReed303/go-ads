// SPDX-License-Identifier: MIT

package adsmqtt

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/otfabric/go-ads/ams"
)

// conn is a connection for the packages client and server. It carries frames of AMS/TCP, each
// of which is one message at the broker.
type conn struct {
	accepted bool // of a listener: one of its peers, and not the connection to the broker
	s        *station
	peer     ams.NetID                         // who is at the other end; zero for that of a client, which has many
	close    func(hurry <-chan struct{}) error // for the owner; it is called once

	mu     sync.Mutex
	frames [][]byte
	rest   []byte
	err    error         // set when it has ended
	wake   chan struct{} // capacity 1: something changed for Read

	done      chan struct{}
	closed    chan struct{} // after done, when close has returned
	left      error         // of close; closed guards it
	readUntil time.Time

	writeMu    sync.Mutex
	out        []byte             // of a frame that is not whole
	spoken     map[ams.NetID]bool // to whom frames went, and true when one came back; mu guards it
	writeUntil time.Time
}

func newConn(s *station, peer ams.NetID, end func(hurry <-chan struct{}) error) *conn {
	return &conn{s: s, peer: peer, close: end, spoken: map[ams.NetID]bool{}, wake: make(chan struct{}, 1), done: make(chan struct{}), closed: make(chan struct{})}
}

func tcpFrame(b []byte) []byte {
	f := make([]byte, tcpHeaderLen, tcpHeaderLen+len(b))
	binary.LittleEndian.PutUint32(f[2:], uint32(len(b)))
	return append(f, b...)
}

// put gives a frame to the reader. It never waits. It returns false when there is no room.
func (c *conn) put(frame []byte) bool {
	n := int64(len(frame))
	if c.s.queued.Add(n) > int64(c.s.cfg.Limits.Queue) {
		c.s.queued.Add(-n)
		return false
	}
	if ended := !c.queue(frame); ended {
		c.s.queued.Add(-n)
		return true // nobody waits for it
	}
	c.s.cfg.Counters.add(&c.s.cfg.Counters.received)
	c.signal()
	return true
}

// queue adds a frame for Read, unless the connection has ended.
func (c *conn) queue(frame []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return false
	}
	c.frames = append(c.frames, frame)
	return true
}

func (c *conn) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Read implements [net.Conn], for one goroutine.
func (c *conn) Read(p []byte) (int, error) {
	for {
		n, has, until, err := c.take(p)
		if has || err != nil {
			return n, err
		}
		if err := c.sleep(until); err != nil {
			return 0, err
		}
	}
}

// take copies what is there to read into p. With nothing, it returns why the connection
// ended, or until when Read waits.
func (c *conn) take(p []byte) (n int, has bool, until time.Time, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.rest) == 0 && len(c.frames) > 0 {
		c.rest, c.frames[0] = c.frames[0], nil
		c.frames = c.frames[1:]
		c.s.queued.Add(-int64(len(c.rest)))
	}
	if len(c.rest) > 0 {
		n = copy(p, c.rest)
		c.rest = c.rest[n:]
		return n, true, until, nil
	}
	return 0, false, c.readUntil, c.err
}

// sleep waits until something changes, or the deadline.
func (c *conn) sleep(until time.Time) error {
	var late <-chan time.Time
	if !until.IsZero() {
		t := time.NewTimer(time.Until(until))
		defer t.Stop()
		late = t.C
	}
	select {
	case <-c.wake:
	case <-c.done:
	case <-late:
		return os.ErrDeadlineExceeded
	}
	return nil
}

var errFrame = errors.New("ads over mqtt: not a frame of AMS/TCP")

// Write implements [net.Conn]. It publishes each frame that p completes.
func (c *conn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.out = append(c.out, p...)
	for len(c.out) >= tcpHeaderLen {
		n := binary.LittleEndian.Uint32(c.out[2:])
		if c.out[0]|c.out[1] != 0 || n < ams.HeaderLen || int64(n) > ams.HeaderLen+int64(c.s.cfg.Limits.FrameData) {
			c.out = nil
			return 0, errFrame
		}
		whole := tcpHeaderLen + int(n)
		if len(c.out) < whole {
			break
		}
		// The library may keep the message for longer than this call takes.
		frame, rest := c.out[tcpHeaderLen:whole:whole], append([]byte(nil), c.out[whole:]...)
		c.out = rest
		if n, err := c.send(frame, len(p)); err != nil {
			return n, err
		}
	}
	return len(p), nil
}

// send returns n with an error when the message may have left. The library does not tell:
// one that it drops because the connection was just lost is a success to it. So only what was
// never given to it is known not to have left.
func (c *conn) send(frame []byte, n int) (int, error) {
	m, to, err := c.s.messageFor(frame)
	if err != nil {
		return 0, err
	}
	until, err := c.speak(to)
	if err != nil {
		return 0, err
	}
	ctx := context.Background()
	if !until.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, until)
		defer cancel()
	}
	if err = c.why(c.s.publish(ctx, m)); err == nil {
		c.s.cfg.Counters.add(&c.s.cfg.Counters.sent)
	}
	return n, err
}

// speak notes that a frame goes to somebody, and returns until when a write waits, or why
// the connection ended.
func (c *conn) speak(to ams.NetID) (until time.Time, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, spoke := c.spoken[to]; !spoke {
		c.spoken[to] = false
	}
	return c.writeUntil, c.err
}

// why returns the reason of an error: when the connection has ended, the library only says that
// there is none.
func (c *conn) why(err error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil && c.err != nil {
		return c.err
	}
	return err
}

// end closes the connection for a reason.
func (c *conn) end(err error) { c.endWithin(err, nil) }

// endWithin is end that waits for the function of Events no longer than until hurry is
// closed.
func (c *conn) endWithin(err error, hurry <-chan struct{}) {
	if c.ended(err) {
		defer close(c.closed)
		c.left = c.close(hurry)
	}
}

// ended notes why the connection ended, and reports whether this is the first time.
func (c *conn) ended(err error) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return false
	}
	c.err = err
	for _, f := range c.frames {
		c.s.queued.Add(-int64(len(f)))
	}
	c.frames = nil
	close(c.done)
	return true
}

// Close implements [net.Conn]. It returns when the broker has the last word of a client, or
// after a short time, also when the connection had ended before. For a function of Events
// that does not return it is [ErrEventsRunning], after [EventsPatience]; called from that
// function, it does not wait for the broker either.
func (c *conn) Close() error { return c.shut(nil) }

// shut is Close with the time that this call has for the function of Events: until
// hurry is closed. Another call, before or after, has its own.
func (c *conn) shut(hurry <-chan struct{}) error {
	c.endWithin(net.ErrClosed, hurry)
	if c.s.notes.inside() {
		if c.accepted {
			// The function of Events of a listener closes the connection of one
			// peer: the listener goes on, and so do its events.
			return nil
		}
		// The function of Events closes its own connection: another goroutine
		// that has ended it may wait for that function.
		return c.s.notes.wait(0, nil)
	}
	if c.accepted {
		hurry = nil // it waits for no function
	}
	select {
	case <-c.closed:
		return c.left
	case <-hurry:
		// Another call closes the connection, and has more time for the function
		// than this one.
		return c.s.notes.settle()
	}
}

// CloseContext is Close that waits for the function of Events no longer than until
// ctx ends: [ErrEventsRunning] comes then at once. Shutdown of a client closes with it.
func (c *conn) CloseContext(ctx context.Context) error { return c.shut(ctx.Done()) }

// gone is the end by the other side.
func (c *conn) gone() { c.end(io.EOF) }

// PeerNetID implements PeerConn of package server.
func (c *conn) PeerNetID() ams.NetID { return c.peer }

func (c *conn) LocalAddr() net.Addr  { return addr(c.s.cfg.Network + "/" + c.s.cfg.NetID.String()) }
func (c *conn) RemoteAddr() net.Addr { return addr(c.s.cfg.Network + "/" + c.peer.String()) }

func (c *conn) SetDeadline(t time.Time) error {
	return errors.Join(c.SetReadDeadline(t), c.SetWriteDeadline(t))
}

func (c *conn) SetReadDeadline(t time.Time) error {
	c.until(&c.readUntil, t)
	c.signal()
	return nil
}

func (c *conn) SetWriteDeadline(t time.Time) error {
	c.until(&c.writeUntil, t)
	return nil
}

// until sets a deadline of the connection.
func (c *conn) until(deadline *time.Time, t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	*deadline = t
}

// addr is a place at the broker.
type addr string

func (addr) Network() string  { return "mqtt" }
func (a addr) String() string { return string(a) }
