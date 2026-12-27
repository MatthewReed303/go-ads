// SPDX-License-Identifier: MIT

package handshake

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-ads/secure"
)

// Conn is a connection with TLS. Its Write tells whether anything left the machine.
type Conn struct {
	*wire
	tls *tls.Conn
}

// wire is the connection below TLS. It counts what is sent.
type wire struct {
	net.Conn
	sent    atomic.Int64
	closing atomic.Bool
}

// closeWait is how long the message about the end of a connection may take.
const closeWait = 200 * time.Millisecond

func (w *wire) Write(b []byte) (int, error) {
	n, err := w.Conn.Write(b)
	w.sent.Add(int64(n))
	return n, err
}

// SetWriteDeadline shortens the five seconds that crypto/tls waits in Close for a
// peer that does not read.
func (w *wire) SetWriteDeadline(t time.Time) error {
	if limit := time.Now().Add(closeWait); w.closing.Load() && t.After(limit) {
		t = limit
	}
	return w.Conn.SetWriteDeadline(t)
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
	before := c.sent.Load()
	if n, err = c.tls.Write(b); err != nil {
		n = int(min(c.sent.Load()-before, int64(len(b))))
	}
	return n, err
}

// Close tells the other side, and closes the connection.
func (c *Conn) Close() error {
	c.closing.Store(true)
	return c.tls.Close()
}

// within runs fn, which has to end before ctx and limit do. After an error the
// connection is closed.
func (c *Conn) within(ctx context.Context, limit time.Duration, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = c.Conn.SetDeadline(time.Unix(1, 0)) })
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
	return secure.Connection{Router: i.netID, Hostname: i.name, Fingerprint: secure.FingerprintOf(s.PeerCertificates[0]), Version: s.Version, CipherSuite: s.CipherSuite}
}
