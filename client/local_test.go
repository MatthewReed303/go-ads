// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/internal/transport"
	"github.com/otfabric/go-ads/secure"
)

var registered = ams.Addr{NetID: plcAddr.NetID, Port: 32768}

// giveBack is a router that has not got a port back yet, or has.
type localTest struct {
	t      *testing.T
	ports  chan ams.Addr // to give
	back   chan uint16   // that came back
	silent bool          // it does not confirm that
}

func (l *localTest) dial(context.Context, string, string) (net.Conn, error) {
	a, b := pipe.Conns("127.0.0.1:50000", "127.0.0.1:48898")
	r := transport.NewTCP(b, 1<<20, time.Hour)
	r.OnControl(func(kind uint16, data []byte) error {
		switch kind {
		case transport.KindPortConnect:
			addr := <-l.ports
			return r.WriteControl(kind, append(addr.NetID[:], transport.Port(addr.Port)...))
		case transport.KindPortClose:
			l.back <- uint16(data[0]) | uint16(data[1])<<8
			if l.silent {
				return nil
			}
			return r.WriteControl(kind, make([]byte, 4))
		}
		return errors.New("unknown")
	})
	go func() {
		defer func() { _ = r.Close() }()
		for {
			h, err := r.Next()
			if err != nil {
				return
			}
			switch h.InvokeID {
			case 1:
				d := device{l.t, r, b, nil}
				d.send(answerTo(h), ok(5, 0, 0, 0))
			case 2:
				_ = r.WriteControl(transport.KindRouterNote, []byte{1, 0, 0, 0})
				_ = r.WriteControl(transport.KindRouterNote, make([]byte, 4))
			}
		}
	}()
	return a, nil
}

func withRegistration(t *testing.T, test func(t *testing.T, l *localTest)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		l := &localTest{t: t, ports: make(chan ams.Addr, 10), back: make(chan uint16, 10)}
		test(t, l)
	})
}

func TestRegistration(t *testing.T) {
	withRegistration(t, func(t *testing.T, l *localTest) {
		l.ports <- registered
		c, err := Dial(t.Context(), "127.0.0.1", WithRegistration(0), WithDialer(l.dial))
		if err != nil {
			t.Fatal(err)
		}
		if c.LocalAddr() != registered {
			t.Error(c.LocalAddr())
		}
		if s, err := c.Device(plcAddr).State(t.Context()); err != nil || s.ADS != adscodec.StateRun {
			t.Error(s, err)
		}
		start := time.Now()
		_ = c.Close()
		_ = c.Close()
		if port := <-l.back; port != registered.Port || time.Since(start) > 0 {
			t.Errorf("port %d after %v", port, time.Since(start))
		}
		<-c.Done()
	})
}

// Shutdown has the time of its context for giving the port of a registration back, and a
// second of the router at most. When the router has not confirmed by then, the
// connection is closed all the same, at that moment and not later, nothing of the client
// is left, and the error says that the router may keep the port, with the error of the
// context in it when the context ended first.
func TestShutdownSaysThatThePortIsKept(t *testing.T) {
	for name, tt := range map[string]struct {
		silent  bool
		time    time.Duration // of the context; 0: it has ended before
		took    time.Duration
		kept    bool
		because error
	}{
		"a context that has ended":                    {false, 0, 0, true, context.Canceled},
		"a context that has ended, a silent router":   {true, 0, 0, true, context.Canceled},
		"a silent router, a context that ends first":  {true, 100 * time.Millisecond, 100 * time.Millisecond, true, context.DeadlineExceeded},
		"a silent router, a context with enough time": {true, time.Minute, transport.GiveBack, true, nil},
		"a router that confirms":                      {false, time.Minute, 0, false, nil},
	} {
		withRegistration(t, func(t *testing.T, l *localTest) {
			l.silent = tt.silent
			l.ports <- registered
			c, err := Dial(t.Context(), "127.0.0.1", WithRegistration(0), WithDialer(l.dial))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			if tt.time > 0 {
				ctx, cancel = context.WithTimeout(t.Context(), tt.time)
			} else {
				cancel()
			}
			defer cancel()
			start := time.Now()
			err = c.Shutdown(ctx)
			// A router that answers at once can have confirmed before the connection closes,
			// also when the context had ended: then there is nothing to say.
			if tt.time == 0 && !tt.silent && err == nil {
				if !c.returned.Load() {
					t.Errorf("%s: no error, and the router did not confirm", name)
				}
				tt.kept, tt.because = false, nil
			}
			if took := time.Since(start); took != tt.took || c.Err() == nil {
				t.Errorf("%s: Shutdown took %v, want %v, and the connection: %v", name, took, tt.took, c.Err())
			}
			if errors.Is(err, ErrPortKept) != tt.kept || (err == nil) == tt.kept || tt.because != nil && !errors.Is(err, tt.because) ||
				tt.because == nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				t.Errorf("%s: %v", name, err)
			}
			if tt.kept && !strings.Contains(err.Error(), fmt.Sprint("port ", registered.Port)) {
				t.Errorf("%s: %v does not name the port", name, err)
			}
			if errors.Is(tt.because, context.DeadlineExceeded) && !errors.Is(err, ErrTimeout) {
				t.Errorf("%s: %v", name, err)
			}
			// Nothing of the client is left, without more time: its goroutines have
			// ended, and the test would not end with one of them waiting.
			synctest.Wait()
			select {
			case <-c.Done():
			default:
				t.Errorf("%s: the client has not ended", name)
			}
			if took := time.Since(start); took != tt.took {
				t.Errorf("%s: the client ended after %v", name, took)
			}
			if tt.time > 0 { // the router was asked: with a context that has ended it may not be
				select {
				case port := <-l.back:
					if port != registered.Port {
						t.Errorf("%s: port %d", name, port)
					}
				default:
					t.Errorf("%s: the router was not asked to take the port back", name)
				}
			}
			// Again, it says the same and waits for nothing. The confirmation of a router that
			// answers can have come since the first time.
			if again := c.Shutdown(ctx); errors.Is(again, ErrPortKept) != (tt.kept && !c.returned.Load()) || time.Since(start) != tt.took {
				t.Errorf("%s, again: %v", name, again)
			}
		})
	}
}

// The end of a client whose router does not answer any more takes a second.
func TestRegistrationGiveBackTimeout(t *testing.T) {
	withRegistration(t, func(t *testing.T, l *localTest) {
		l.silent = true
		l.ports <- registered
		c, err := Dial(t.Context(), "127.0.0.1", WithRegistration(0), WithDialer(l.dial))
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_ = c.Close()
		if d := time.Since(start); d != transport.GiveBack {
			t.Error(d)
		}
		want(t, c.Err(), ErrClosed)
		<-c.Done()
	})
}

// A session registers again when its router stops, and has another address then.
func TestRegistrationSession(t *testing.T) {
	withRegistration(t, func(t *testing.T, l *localTest) {
		l.ports <- registered
		s, err := DialSession(t.Context(), "127.0.0.1", Reconnect{}, WithRegistration(0), WithDialer(l.dial))
		if err != nil {
			t.Fatal(err)
		}
		c, _ := s.Client()
		_, _ = c.Device(plcAddr).State(t.Context())
		_, err = c.Device(plcAddr).State(t.Context())
		want(t, err, ErrRouterStopped, ErrConnectionLost, ErrOutcomeUnknown)
		next := ams.Addr{NetID: registered.NetID, Port: 32769}
		l.ports <- next
		if c, err = s.WaitClient(t.Context()); err != nil || c.LocalAddr() != next {
			t.Error(err)
		}
		_ = s.Close()
		if port := <-l.back; port != next.Port {
			t.Error(port)
		}
		<-s.Done()
	})
}

// While the port is given back, nothing that arrives counts any more.
func TestRegistrationClosing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := pipe.Conns("127.0.0.1:50000", "127.0.0.1:48898")
		d := &device{t, transport.NewTCP(b, 1<<20, time.Hour), b, nil}
		closes := make(chan struct{}, 1)
		d.OnControl(func(kind uint16, _ []byte) error {
			if kind == transport.KindPortConnect {
				return d.WriteControl(kind, append(registered.NetID[:], transport.Port(registered.Port)...))
			}
			closes <- struct{}{}
			return nil
		})
		go func() { _, _ = d.Next() }()
		c, err := Dial(t.Context(), "127.0.0.1", WithRegistration(0), WithDialer(func(context.Context, string, string) (net.Conn, error) { return a, nil }))
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = c.Close() }()
		<-closes
		d.send(ams.Header{Target: registered, Source: plcAddr, Command: adscodec.CmdNotification, StateFlags: adscodec.FlagCommand}, nil)
		_ = b.Close()
		<-c.Done()
		if s := c.Stats(); s.Notifications != 0 || s.Unmatched != 0 || s.Malformed != 0 {
			t.Errorf("%+v", s)
		}
	})
	// A frame that is not known ends the connection.
	synctest.Test(t, func(t *testing.T) {
		a, b := pipe.Conns("127.0.0.1:50000", "127.0.0.1:48898")
		r := transport.NewTCP(b, 1<<20, time.Hour)
		r.OnControl(func(kind uint16, _ []byte) error {
			_ = r.WriteControl(kind, append(registered.NetID[:], transport.Port(registered.Port)...))
			return r.WriteControl(0x99, nil)
		})
		go func() { _, _ = r.Next(); _ = r.Close() }()
		c, err := Dial(t.Context(), "127.0.0.1", WithRegistration(0), WithDialer(func(context.Context, string, string) (net.Conn, error) { return a, nil }))
		if err != nil {
			t.Fatal(err)
		}
		<-c.Disconnected()
		want(t, c.Err(), ErrConnectionLost, transport.ErrFraming)
		_ = c.Close()
		<-c.Done()
	})
}

func TestRegistrationRefused(t *testing.T) {
	withRegistration(t, func(t *testing.T, l *localTest) {
		for _, o := range []Option{WithLocalAddr(localAddr), WithTLS(secure.Client{})} {
			if _, err := Dial(t.Context(), "127.0.0.1", WithRegistration(0), o); err == nil {
				t.Error("accepted")
			}
		}
		if _, err := Dial(t.Context(), "unix:/x", WithTLS(secure.Client{})); err == nil {
			t.Error("TLS on a Unix socket")
		}
		l.ports <- ams.Addr{}
		_, err := Dial(t.Context(), "unix:/x", WithRegistration(851), WithDialer(l.dial))
		want(t, err, ErrPortRefused)
	})
}

// Without a registration, a Unix socket has no address to take the NetID from.
func TestUnixSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "ads") // that of the test is too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "s")
	if _, err := Dial(t.Context(), "unix:"+path); err == nil {
		t.Error("nobody listens")
	}
	if got := localRouter([]string{path + "x", path}); got != "127.0.0.1:48898" {
		t.Error(got)
	}
	ln, err := new(net.ListenConfig).Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	if got := localRouter([]string{path + "x", path}); got != "unix:"+path {
		t.Error(got)
	}
	if got := LocalRouterAddress(); got != localRouter(localSockets) {
		t.Error(got)
	}
	if _, err := Dial(t.Context(), "unix:"+path); err == nil || !bytes.Contains([]byte(err.Error()), []byte("WithRegistration")) {
		t.Error(err)
	}
	c, err := Dial(t.Context(), "unix:"+path, WithLocalAddr(localAddr))
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	<-c.Done()
}

// brokenConn cannot be written to any more when broken is set.
type brokenConn struct {
	net.Conn
	broken atomic.Bool
}

func (c *brokenConn) Write(b []byte) (int, error) {
	if c.broken.Load() {
		return 0, io.ErrClosedPipe
	}
	return c.Conn.Write(b)
}

// When the port cannot be given back, Close does not wait for the router.
func TestRegistrationGiveBackFails(t *testing.T) {
	withRegistration(t, func(t *testing.T, l *localTest) {
		l.ports <- registered
		var conn *brokenConn
		c, err := Dial(t.Context(), "127.0.0.1", WithRegistration(0), WithDialer(func(ctx context.Context, network, address string) (net.Conn, error) {
			nc, err := l.dial(ctx, network, address)
			conn = &brokenConn{Conn: nc}
			return conn, err
		}))
		if err != nil {
			t.Fatal(err)
		}
		conn.broken.Store(true)
		start := time.Now()
		_ = c.Close()
		<-c.Done()
		if d := time.Since(start); d != 0 {
			t.Error(d)
		}
	})
}
