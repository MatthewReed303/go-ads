// SPDX-License-Identifier: MIT

package adsserial

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/otfabric/go-ads/ams"
)

var (
	// ErrNoAcknowledge ends a connection: the other end did not confirm a frame. Whether it
	// has it, and did what it says, is not known.
	ErrNoAcknowledge = errors.New("ads over a serial line: no acknowledgement")
	// ErrTooLong ends a connection: a frame has more than [MaxData] bytes of data. It was
	// not sent.
	ErrTooLong = errors.New("ads over a serial line: the frame is too long")
)

// Config says how to use the line. The zero value is for one between two devices.
type Config struct {
	// Address and Peer are the addresses of the two ends in the frames, for a line with
	// more than two. Between two both can be 0.
	Address, Peer byte
	// AckTimeout is how long the other end has to confirm a frame, from when the port took
	// it; 1 s by default. The time that the longest frame takes on the line comes on top
	// for a port that does not wait for it: 0.3 s with 9600 baud.
	AckTimeout time.Duration
	// Repeats is how often a frame is sent again that was not confirmed; 0 by default.
	//
	// Beckhoff describes repeating, but not that a receiver throws away what it has
	// already. One that does not would execute a request twice when only the confirmation
	// was lost, such as a write or a method call. This package does throw it away.
	Repeats int
	// Idle is after which time without a frame the next one can have any number; 10 s by
	// default. Beckhoff has such a time and does not say how long it is. It has to be longer
	// than the other end goes on repeating a frame.
	Idle time.Duration
}

func (c Config) prepare() (Config, error) {
	if c.AckTimeout == 0 {
		c.AckTimeout = time.Second
	}
	if c.Idle == 0 {
		c.Idle = 10 * time.Second
	}
	if c.AckTimeout < 0 || c.Repeats < 0 || c.Repeats > 100 || c.Idle < 0 {
		return c, errors.New("ads over a serial line: a time is negative, or Repeats is not from 0 to 100")
	}
	if patience := c.AckTimeout * time.Duration(c.Repeats+1); c.Idle <= patience {
		return c, fmt.Errorf("ads over a serial line: Idle has to be longer than all attempts, which take %v: a frame could be taken twice", patience)
	}
	return c, nil
}

// conn gives a client or a server AMS/TCP frames, and has serial ones on the other side.
type conn struct {
	net.Conn // the end for the client or the server
	in       net.Conn
	port     io.ReadWriteCloser
	cfg      Config
	peer     ams.NetID
	acks     chan byte
	queue    chan []byte
	done     chan struct{}

	write sync.Mutex // one frame at a time on the line
	once  sync.Once
	cause error // before done is closed
	wg    sync.WaitGroup
}

// open takes the port over, and closes it with the connection.
func open(port io.ReadWriteCloser, cfg Config, peer ams.NetID) *conn {
	outer, inner := net.Pipe()
	c := &conn{Conn: outer, in: inner, port: port, cfg: cfg, peer: peer, acks: make(chan byte, 1), queue: make(chan []byte, queued), done: make(chan struct{})}
	c.wg.Add(3)
	go func() { defer c.wg.Done(); c.end(c.send()) }()
	go func() { defer c.wg.Done(); c.end(c.receive()) }()
	go func() { defer c.wg.Done(); c.end(c.hand()) }()
	return c
}

func (c *conn) end(err error) {
	c.once.Do(func() {
		c.cause = err
		close(c.done)
		_ = c.port.Close()
		_ = c.in.Close()
	})
}

// Close closes the port, and waits until nothing uses it any more.
func (c *conn) Close() error {
	c.end(net.ErrClosed)
	err := c.Conn.Close()
	c.wg.Wait()
	return err
}

// Read, Write and the deadlines say why the connection has ended.
func (c *conn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	return n, c.why(err)
}

func (c *conn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	return n, c.why(err)
}

func (c *conn) SetReadDeadline(t time.Time) error  { return c.why(c.Conn.SetReadDeadline(t)) }
func (c *conn) SetWriteDeadline(t time.Time) error { return c.why(c.Conn.SetWriteDeadline(t)) }

func (c *conn) why(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) {
		<-c.done
		return c.cause
	}
	return err
}

type address struct{}

func (address) Network() string { return "serial" }
func (address) String() string  { return "serial" }

func (c *conn) LocalAddr() net.Addr  { return address{} }
func (c *conn) RemoteAddr() net.Addr { return address{} }

// PeerNetID implements [server.PeerConn].
func (c *conn) PeerNetID() ams.NetID { return c.peer }

// MaxData limits what the server sends.
func (c *conn) MaxData() int { return MaxData }

func (c *conn) put(f frame) error {
	c.write.Lock()
	defer c.write.Unlock()
	f.from = c.cfg.Address
	b := f.append(make([]byte, 0, overhead+len(f.data)))
	n, err := c.port.Write(b)
	if err == nil && n < len(b) {
		err = io.ErrShortWrite
	}
	return err
}

const (
	tcpHead = 6   // two reserved bytes and the length
	queued  = 256 // frames that the client or the server has not read
)

// hand gives the client or the server the frames, apart from receive: confirmations have to
// be read also while a server has no room for another request.
func (c *conn) hand() error {
	for {
		select {
		case b := <-c.queue:
			if _, err := c.in.Write(b); err != nil {
				return err
			}
		case <-c.done:
			return c.cause
		}
	}
}

func (c *conn) send() error {
	// The other end may still count from an earlier connection.
	if err := c.put(frame{cookie: cookieReset, to: c.cfg.Peer}); err != nil {
		return err
	}
	b := make([]byte, tcpHead+maxUser)
	for number := byte(0); ; number++ {
		if _, err := io.ReadFull(c.in, b[:tcpHead]); err != nil {
			return err
		}
		n := binary.LittleEndian.Uint32(b[2:])
		if n > maxUser {
			return fmt.Errorf("%w: %d bytes with the AMS header, and %d fit", ErrTooLong, n, maxUser)
		}
		if _, err := io.ReadFull(c.in, b[tcpHead:tcpHead+n]); err != nil {
			return err
		}
		if err := c.deliver(frame{cookie: cookieData, to: c.cfg.Peer, number: number, data: b[tcpHead : tcpHead+n]}); err != nil {
			return err
		}
	}
}

// deliver sends a frame and waits until the other end has confirmed it.
func (c *conn) deliver(f frame) error {
	for range c.cfg.Repeats + 1 {
		if err := c.put(f); err != nil {
			return err
		}
		late := time.NewTimer(c.cfg.AckTimeout)
		for waiting := true; waiting; {
			select {
			case n := <-c.acks:
				if n == f.number {
					late.Stop()
					return nil
				}
			case <-late.C:
				waiting = false
			case <-c.done:
				late.Stop()
				return c.cause
			}
		}
	}
	_ = c.put(frame{cookie: cookieReset, to: c.cfg.Peer})
	return fmt.Errorf("%w within %v, sent %d times", ErrNoAcknowledge, c.cfg.AckTimeout, c.cfg.Repeats+1)
}

func (c *conn) receive() error {
	var (
		buffer  []byte
		part    = make([]byte, 512)
		heard   time.Time // when the last bytes came
		expects = false   // the next frame has to have number
		number  byte
		taken   time.Time // when the last frame was taken
	)
	for {
		n, err := c.port.Read(part)
		if now := time.Now(); n > 0 {
			if now.Sub(heard) >= c.cfg.AckTimeout {
				buffer = buffer[:0] // the rest of a frame does not come that late
			}
			heard = now
		}
		buffer = append(buffer, part[:n]...)
		for {
			f, rest, ok := next(buffer)
			buffer = rest
			if !ok {
				break
			}
			if f.to != c.cfg.Address || f.from != c.cfg.Peer {
				continue
			}
			switch f.cookie {
			case cookieAck:
				select {
				case c.acks <- f.number:
				default: // nobody waits for that many
				}
			case cookieReset:
				expects = false
			case cookieData:
				again := false
				if expects && time.Since(taken) < c.cfg.Idle {
					again = f.number == number-1
					if !again && f.number != number {
						continue // it is not confirmed, and the other end resets
					}
				}
				if len(c.queue) == cap(c.queue) {
					continue // not confirmed, so the other end does not count on it
				}
				if err := c.put(frame{cookie: cookieAck, to: f.from, number: f.number}); err != nil {
					return err
				}
				expects, number, taken = true, f.number+1, time.Now()
				if again {
					continue
				}
				whole := binary.LittleEndian.AppendUint32(make([]byte, 2, tcpHead+len(f.data)), uint32(min(len(f.data), maxUser)))
				c.queue <- append(whole, f.data...)
			}
		}
		if err != nil {
			return err
		}
	}
}
