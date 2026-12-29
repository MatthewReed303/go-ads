// SPDX-License-Identifier: MIT

// Package adsserial carries ADS over a serial line, as Beckhoff specifies it: AMS frames of
// at most 255 bytes with an address, a number and a checksum, each confirmed by the other
// end.
//
// [Port] opens a serial port with [go-serial]. An [Open] of your own can return anything else
// that carries bytes. ADS has no login and the line no protection: whoever is on it can do
// what a client can.
//
// No other implementation has it and no device was asked, so it was tested with itself
// and with the example of Beckhoff only.
//
// [go-serial]: https://github.com/otfabric/go-serial
package adsserial

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// Open opens the line. A Read waits for bytes, and can return without any after a while.
// Close ends one that waits: the connection waits for that. The line is opened
// again for each new connection, and closed before.
type Open func(ctx context.Context) (io.ReadWriteCloser, error)

// Dial opens the port and returns a client. [client.WithLocalAddr] is necessary.
//
// Requests and answers have at most [MaxData] bytes, so symbols and types are read one by
// one. [client.WithLimits] replaces that limit: set FrameData to MaxData there.
func Dial(ctx context.Context, open Open, cfg Config, opts ...client.Option) (*client.Client, error) {
	opts, err := options(open, cfg, opts)
	if err != nil {
		return nil, err
	}
	return client.Dial(ctx, "serial", opts...)
}

// DialSession is [Dial] for a [client.Session], which opens the port again after an error.
// It sends no request again.
//
// A line does not tell the device that the client began again. What the earlier connection
// subscribed to stays at the device, so after each reconnect one more notification is there
// and its samples come as well, up to the limits of the device. [client.WithPruning] deletes
// them; it is not the default, because it is right only for a client that is the only user of
// its AMS address.
func DialSession(ctx context.Context, open Open, cfg Config, r client.Reconnect, opts ...client.Option) (*client.Session, error) {
	opts, err := options(open, cfg, opts)
	if err != nil {
		return nil, err
	}
	return client.DialSession(ctx, "serial", r, opts...)
}

func options(o Open, cfg Config, opts []client.Option) ([]client.Option, error) {
	cfg, err := cfg.prepare()
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, errNoOpen
	}
	all := append([]client.Option{client.WithLimits(client.Limits{FrameData: MaxData})}, opts...)
	came := &numbers{} // of the line: a session opens one connection after the other
	return append(all, client.WithDialer(func(ctx context.Context, _, _ string) (net.Conn, error) {
		port, err := o(ctx)
		if err != nil {
			return nil, err
		}
		return open(port, cfg, ams.NetID{}, came), nil
	})), nil
}

var errNoOpen = errors.New("ads over a serial line: no function that opens the port")

// Listen returns a listener for [server.Server.Serve] with one connection at a time, for the
// client with this NetID, which the server lets in with [server.WithPeer]. The line does not
// prove who is there.
//
// Listen opens the port. When the connection ends it is opened again, and as long as that
// fails, the server tries again about every second.
//
// Answers and samples with more than [MaxData] bytes become errors: a client reads symbols
// one by one.
func Listen(ctx context.Context, open Open, cfg Config, peer ams.NetID) (net.Listener, error) {
	cfg, err := cfg.prepare()
	if err != nil {
		return nil, err
	}
	if open == nil {
		return nil, errNoOpen
	}
	port, err := open(ctx)
	if err != nil {
		return nil, fmt.Errorf("ads over a serial line: open the port: %w", err)
	}
	l := &listener{closed: make(chan struct{}), open: open, cfg: cfg, peer: peer, first: port, came: &numbers{}}
	l.ctx, l.cancel = context.WithCancel(context.WithoutCancel(ctx))
	return l, nil
}

type listener struct {
	open   Open
	cfg    Config
	peer   ams.NetID
	ctx    context.Context
	cancel context.CancelFunc

	begun  atomic.Bool   // there was a Close
	closed chan struct{} // closed when the first one is done
	left   error         // of that one; closed guards it

	mu    sync.Mutex
	first io.ReadWriteCloser // the port that Listen opened, until it is used
	last  *conn
	came  *numbers // of the line, for one connection after the other
}

var _ server.PeerConn = (*conn)(nil)

func (l *listener) Accept() (net.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last != nil {
		select {
		case <-l.last.done:
			l.last.wg.Wait() // the port is free
		case <-l.ctx.Done():
		}
	}
	if l.ctx.Err() != nil {
		return nil, net.ErrClosed
	}
	port := l.first
	l.first = nil
	if port == nil {
		var err error
		if port, err = l.open(l.ctx); err != nil {
			return nil, fmt.Errorf("ads over a serial line: open the port: %w", err)
		}
	}
	l.last = open(port, l.cfg, l.peer, l.came)
	return l.last, nil
}

// Close ends an Accept that waits, and closes the port that no connection has. Every call
// returns when that is done.
func (l *listener) Close() error {
	l.cancel()
	if !l.begun.CompareAndSwap(false, true) {
		<-l.closed
		return l.left
	}
	defer close(l.closed)
	if port := l.unused(); port != nil {
		l.left = port.Close() // without the mutex: the port is of the application
	}
	return l.left
}

// unused takes the first port, when no Accept has it.
func (l *listener) unused() io.ReadWriteCloser {
	l.mu.Lock()
	defer l.mu.Unlock()
	port := l.first
	l.first = nil
	return port
}

func (l *listener) Addr() net.Addr { return address{} }
