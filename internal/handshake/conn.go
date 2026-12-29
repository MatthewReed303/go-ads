// SPDX-License-Identifier: MIT

package handshake

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-ads/secure"
)

// Conn is a connection with TLS. Its Write tells whether anything left the machine.
type Conn struct {
	*wire
	tls *tls.Conn
}

// wire is the connection below TLS. It counts what is sent, and limits how long that
// takes: crypto/tls also writes while it reads, such as the answer to a new key.
type wire struct {
	net.Conn
	sent atomic.Int64

	mu       sync.Mutex
	users    int       // calls that write with deadline
	deadline time.Time // of the user of the connection
	end      time.Time // when Close gives up; zero before it
}

const (
	// closeWait is how long Close may take: what is being written, and the message
	// about the end.
	closeWait = 200 * time.Millisecond
	// ownWait is how long a write of crypto/tls itself may take. The deadline of the
	// last frame says nothing about it, and has often passed.
	ownWait = 10 * time.Second
)

func (w *wire) Write(b []byte) (int, error) {
	w.own()
	n, err := w.Conn.Write(b)
	w.sent.Add(int64(n))
	return n, err
}

// own gives a write of crypto/tls itself its deadline. The mutex is released by a
// deferred call, here and everywhere in the package.
func (w *wire) own() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.users == 0 {
		_ = w.limit(time.Now().Add(ownWait)) // Write fails too when this does
	}
}

// limit sets the deadline of all writes, also of one that waits. w is locked.
func (w *wire) limit(t time.Time) error {
	if !w.end.IsZero() && (t.IsZero() || t.After(w.end)) {
		t = w.end
	}
	return w.Conn.SetWriteDeadline(t)
}

// SetWriteDeadline is for crypto/tls, which gives a peer that does not read five
// seconds in Close.
func (w *wire) SetWriteDeadline(t time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.limit(t)
}

// use has writes keep to the deadline of the user until the function it returns is
// called.
func (w *wire) use() func() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.users++
	_ = w.limit(w.deadline) // a write fails too when this does
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.users--
	}
}

func newConn(nc net.Conn, side func(net.Conn, *tls.Config) *tls.Conn, c *tls.Config) *Conn {
	w := &wire{Conn: nc}
	return &Conn{wire: w, tls: side(w, c)}
}

// Read implements [net.Conn].
func (c *Conn) Read(b []byte) (int, error) { return c.tls.Read(b) }

// Write implements [net.Conn]. After an error n is not the number of bytes of b that
// were sent, which nobody can tell: it is 0 only when nothing left the machine.
// crypto/tls says 0 also when a part of the encrypted record is on its way. What else
// left during the call counts too, such as the answer to a new key.
func (c *Conn) Write(b []byte) (n int, err error) {
	defer c.use()()
	before := c.sent.Load()
	if n, err = c.tls.Write(b); err != nil {
		n = int(min(c.sent.Load()-before, int64(len(b))))
	}
	return n, err
}

// SetWriteDeadline implements [net.Conn]. It is for Write only.
func (c *Conn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadline = t
	return c.limit(t)
}

// SetDeadline implements [net.Conn].
func (c *Conn) SetDeadline(t time.Time) error {
	return errors.Join(c.SetReadDeadline(t), c.SetWriteDeadline(t))
}

// Close tells the other side, and closes the connection. crypto/tls first waits for a
// write of its own, which therefore gets a deadline here.
func (c *Conn) Close() error {
	c.ending()
	return c.tls.Close()
}

func (c *Conn) ending() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.end.IsZero() {
		c.end = time.Now().Add(closeWait)
		_ = c.limit(c.end) // closing fails too when this does
	}
}

// within runs fn, which has to end before ctx and limit do. After an error the
// connection is closed.
func (c *Conn) within(ctx context.Context, limit time.Duration, fn func(context.Context) error) error {
	defer c.use()() // the handshake is ours
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Unix(1, 0)) })
	err := fn(ctx)
	if !stop() && ctx.Err() != nil { // the connection is of no use any more
		err = fmt.Errorf("ads: secure: %w", ctx.Err())
	}
	if err != nil {
		_ = c.Close()
	}
	return err
}

func (c *Conn) about(i info) secure.Connection {
	s := c.tls.ConnectionState()
	cert := s.PeerCertificates[0]
	about := secure.Connection{Router: i.netID, Hostname: i.name, Fingerprint: secure.FingerprintOf(cert), Version: s.Version, CipherSuite: s.CipherSuite,
		CommonName: cert.Subject.CommonName, NotAfter: cert.NotAfter}
	if cert.SerialNumber != nil {
		about.SerialNumber = cert.SerialNumber.Text(16)
	}
	return about
}
