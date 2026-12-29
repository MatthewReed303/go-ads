// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
)

// failing is a connection of another transport one of whose methods does not return, from
// the moment that it is told.
type failing struct {
	net.Conn
	where string
	fail  func()
	now   *atomic.Bool
}

func (f failing) at(where string) {
	if f.where == where && f.now.Load() {
		f.fail()
	}
}

func (f failing) Read(b []byte) (int, error)  { f.at("Read"); return f.Conn.Read(b) }
func (f failing) Write(b []byte) (int, error) { f.at("Write"); return f.Conn.Write(b) }
func (f failing) SetWriteDeadline(t time.Time) error {
	f.at("SetWriteDeadline")
	return f.Conn.SetWriteDeadline(t)
}
func (f failing) RemoteAddr() net.Addr { f.at("RemoteAddr"); return f.Conn.RemoteAddr() }
func (f failing) Close() error {
	defer func() { _ = f.Conn.Close() }()
	f.at("Close")
	return nil
}

// failingListener has such connections: the first ones, as many as first says.
type failingListener struct {
	*pipe.Listener
	like  failing
	first *atomic.Int32
}

func (l failingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil || l.first.Add(-1) < 0 {
		return c, err
	}
	f := l.like
	f.Conn = c
	return f, nil
}

// A connection of another transport whose method panics, or ends the goroutine that calls
// it, ends alone: it is counted and logged, has its event of the end, and leaves no memory
// and no place behind. The server goes on.
func TestConnectionThatDoesNotReturn(t *testing.T) {
	for how, fail := range fails {
		for _, where := range []string{"Read", "Write", "SetWriteDeadline", "Close"} {
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				kinds := map[server.EventKind]int{}
				var log logged
				s, err := server.New(plc, server.WithRoute(clientID, clientIP), server.WithLogger(log.logger()), server.WithEvents(func(e server.Event) {
					mu.Lock()
					defer mu.Unlock()
					if e.ConnID == 1 {
						kinds[e.Kind]++
					}
				}))
				must(t, err, s.AddSymbol(server.Symbol{Name: "x", Type: "INT", Writable: true}))
				now, first := new(atomic.Bool), new(atomic.Int32)
				first.Store(1)
				ln := failingListener{pipe.Listen("192.0.2.10:48898"), failing{nil, where, fail, now}, first}
				served := make(chan error, 1)
				go func() { served <- s.Serve(ln) }()
				c, err := ln.Dialer("192.0.2.20:5000")(t.Context(), "", "")
				must(t, err)
				p := play(t, c)
				ask := func(id uint32) {
					_, _ = p.Write(append(ams.Header{Source: source, Target: plc, Command: adscodec.CmdRead, InvokeID: id, StateFlags: 4, Length: 12}.Append(nil), words(server.SymbolGroup, 0, 2)...))
				}
				ask(1)
				synctest.Wait()
				now.Store(true)
				ask(2) // more than one: some wait in the queue when the writer ends
				ask(3)
				synctest.Wait()
				_ = c.Close()
				time.Sleep(time.Minute)
				synctest.Wait()
				st := s.Stats()
				if st.Connections != 0 || st.Memory != 0 || st.Faults != 0 || st.Panics == 0 {
					t.Errorf("%s that %s: left %+v", where, how, st)
				}
				mu.Lock()
				if kinds[server.ConnectionAccepted] != 1 || kinds[server.ConnectionClosed] != 1 {
					t.Errorf("%s that %s: events %v", where, how, kinds)
				}
				mu.Unlock()
				if records, text := log.records(t); with(records, "ads server: callback panicked", map[string]any{"callback": "connection", "level": "ERROR"}) == nil {
					t.Errorf("%s that %s: %s", where, how, text)
				}
				other, err := client.Dial(t.Context(), "plc", client.WithDialer(ln.Dialer("192.0.2.20:5001")))
				if err != nil {
					t.Errorf("%s that %s: the next client: %v", where, how, err)
				} else {
					_, err := other.Device(plc).State(t.Context())
					must(t, err)
					_ = other.Close()
					<-other.Done()
				}
				must(t, s.Close())
				<-served
				<-s.Done()
			})
		}
	}
}

// Close and Shutdown end every connection and return, also when the one that comes first
// panics in its Close, or ends the goroutine: then that of who called ends, and what Close
// has to do is done before.
func TestCloseOfConnectionsThatDoNotReturn(t *testing.T) {
	for how, fail := range fails {
		for _, end := range []string{"Close", "Shutdown"} {
			synctest.Test(t, func(t *testing.T) {
				s, err := server.New(plc, server.WithRoute(clientID, clientIP))
				must(t, err)
				now, first := new(atomic.Bool), new(atomic.Int32)
				now.Store(true)
				first.Store(3)
				ln := failingListener{pipe.Listen("192.0.2.10:48898"), failing{nil, "Close", fail, now}, first}
				served := make(chan error, 1)
				go func() { served <- s.Serve(ln) }()
				for range 5 {
					c, err := ln.Dialer("192.0.2.20:5000")(t.Context(), "", "")
					must(t, err)
					defer func() { _ = c.Close() }()
				}
				synctest.Wait()
				over := make(chan struct{})
				go func() {
					defer close(over)
					if end == "Close" {
						_ = s.Close()
					} else {
						_ = s.Shutdown(context.Background())
					}
				}()
				synctest.Wait()
				<-over
				if end == "Shutdown" {
					_ = s.Close() // Shutdown that lost its goroutine did not come to it
				}
				select {
				case <-s.Done():
				case <-time.After(time.Minute):
					t.Fatalf("%s, a connection that %s: the server did not end", end, how)
				}
				<-served
				if st := s.Stats(); st.Connections != 0 || st.Memory != 0 || st.Faults != 0 || st.Panics < 3 {
					t.Errorf("%s, a connection that %s: %+v", end, how, st)
				}
			})
		}
	}
}

// A connection that fails before it is one is closed, and the listener goes on.
func TestConnectionThatFailsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := server.New(plc, server.WithRoute(clientID, clientIP))
		must(t, err)
		now, first := new(atomic.Bool), new(atomic.Int32)
		now.Store(true)
		first.Store(1)
		ln := failingListener{pipe.Listen("192.0.2.10:48898"), failing{nil, "RemoteAddr", fails["panics"], now}, first}
		served := make(chan error, 1)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("Serve panicked: %v", r)
					served <- nil
				}
			}()
			served <- s.Serve(ln)
		}()
		c, err := ln.Dialer("192.0.2.20:5000")(t.Context(), "", "")
		must(t, err)
		if _, err := c.Read(make([]byte, 1)); err == nil {
			t.Error("the connection is open")
		}
		other, err := client.Dial(t.Context(), "plc", client.WithDialer(ln.Dialer("192.0.2.20:5001")))
		must(t, err)
		if _, err := other.Device(plc).State(t.Context()); err != nil {
			t.Error(err)
		}
		_ = other.Close()
		<-other.Done()
		if st := s.Stats(); st.Panics != 1 || st.Faults != 0 {
			t.Errorf("%+v", st)
		}
		must(t, s.Close())
		<-served
		<-s.Done()
	})
}

// waitingListener is a listener whose Close waits for a function of the application, as that of
// package adsmqtt does: for 5 s at most, or until the context ends.
type waitingListener struct {
	*pipe.Listener
	call func()
}

func (l waitingListener) Close() error { return l.CloseContext(context.Background()) }
func (l waitingListener) CloseContext(ctx context.Context) error {
	_ = l.Listener.Close()
	done := make(chan struct{})
	go func() { defer close(done); l.call() }()
	select {
	case <-done:
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
	}
	return nil
}

// The server closes its listeners without its mutex: a function of the application that a
// listener waits for can read the counters, and even close the server.
func TestListenerClosedOutsideOfTheMutex(t *testing.T) {
	for _, how := range []string{"Close", "Shutdown"} {
		for what, call := range map[string]func(s *server.Server){
			"reads the counters": func(s *server.Server) { _ = s.Stats() },
			"lists the clients":  func(s *server.Server) { _ = s.Clients() },
			"serves another":     func(s *server.Server) { _ = s.Serve(pipe.Listen("192.0.2.10:48899")) },
		} {
			s, err := server.New(plc, server.WithRoute(clientID, clientIP))
			must(t, err)
			ln := waitingListener{pipe.Listen("192.0.2.10:48898"), func() { call(s) }}
			served := make(chan error, 1)
			go func() { served <- s.Serve(ln) }()
			c, err := ln.Dialer("192.0.2.20:5000")(t.Context(), "", "")
			must(t, err)
			start := time.Now()
			if how == "Close" {
				must(t, s.Close())
			} else {
				must(t, s.Shutdown(t.Context()))
			}
			if took := time.Since(start); took > 2*time.Second {
				t.Errorf("%s, with a listener that waits for a function that %s: %v", how, what, took)
			}
			<-served
			<-s.Done()
			_ = c.Close()
		}
	}
}

// A listener that comes while the server closes is not missed: it is closed when Serve
// returns, whoever came first.
func TestListenerWhileClosing(t *testing.T) {
	for range 200 {
		s, err := server.New(plc)
		must(t, err)
		listeners := make([]*pipe.Listener, 4)
		var all sync.WaitGroup
		for i := range listeners {
			listeners[i] = pipe.Listen("192.0.2.10:48898")
			all.Go(func() { _ = s.Serve(listeners[i]) })
		}
		must(t, s.Close())
		all.Wait() // each of them returned
		for _, ln := range listeners {
			if _, err := ln.Accept(); err == nil {
				t.Fatal("a listener is open")
			}
		}
		<-s.Done()
	}
}

// The function that connects to a device on another machine can panic, end its goroutine or
// return nothing: the request gets its answer, and the next one after that connects again.
func TestDialThatDoesNotReturn(t *testing.T) {
	ways := map[string]func(){"returns nothing": func() {}}
	for how, fail := range fails {
		ways[how] = fail
	}
	for how, fail := range ways {
		var now atomic.Bool
		now.Store(true)
		atDeviceWith(t, nil, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, nil, func(t *testing.T, g gateway, _ *server.Server) {
			c := g.dial(t, source, client.WithRequestTimeout(time.Minute))
			defer shut(t, c)
			start := time.Now()
			_, err := c.Device(far).State(t.Context())
			if code(t, "a function that "+how, err, adscodec.CodeHostUnreachable); time.Since(start) > 10*time.Second {
				t.Errorf("a function that %s: after %v", how, time.Since(start))
			}
			time.Sleep(5 * time.Second)
			now.Store(false)
			if _, err := c.Device(far).State(t.Context()); err != nil {
				t.Errorf("after a function that %s: %v", how, err)
			}
			synctest.Wait()
			if st := g.Stats(); st.Panics != 1 || st.Faults != 0 || st.Memory != 0 {
				t.Errorf("a function that %s: %+v", how, st)
			}
		}, func(ctx context.Context, dial func(context.Context) (net.Conn, error)) (net.Conn, error) {
			if now.Load() {
				fail()
				return nil, nil
			}
			return dial(ctx)
		})
	}
}

// brokenListener has a Close that ends the listener and does not return the first time.
type brokenListener struct {
	*pipe.Listener
	fail func()
	once *atomic.Bool
}

func (l brokenListener) Close() error {
	_ = l.Listener.Close()
	if !l.once.Swap(true) {
		l.fail()
	}
	return nil
}

// A listener whose Close panics or ends its goroutine is counted, whichever way the
// server ends, and the server ends all the same.
func TestCloseOfAListenerThatDoesNotReturn(t *testing.T) {
	for how, fail := range fails {
		for end, stop := range map[string]func(context.Context, *server.Server){
			"Close":    func(_ context.Context, s *server.Server) { _ = s.Close() },
			"Shutdown": func(_ context.Context, s *server.Server) { _ = s.Shutdown(context.Background()) },
			"Shutdown with a deadline": func(ctx context.Context, s *server.Server) {
				ctx, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				_ = s.Shutdown(ctx)
			},
		} {
			synctest.Test(t, func(t *testing.T) {
				s, err := server.New(plc, server.WithRoute(clientID, clientIP))
				must(t, err)
				served := make(chan struct{})
				go func() {
					defer close(served)
					_ = s.Serve(brokenListener{pipe.Listen("192.0.2.10:48898"), fail, new(atomic.Bool)})
				}()
				synctest.Wait()
				over := make(chan struct{})
				start := time.Now()
				go func() { defer close(over); stop(t.Context(), s) }()
				<-over
				if took := time.Since(start); took > 2*time.Second {
					t.Errorf("%s, a listener that %s: %v", end, how, took)
				}
				_ = s.Close() // for one that lost its goroutine
				<-served
				<-s.Done()
				if st := s.Stats(); st.Panics != 1 || st.Faults != 0 {
					t.Errorf("%s, a listener that %s: %+v", end, how, st)
				}
			})
		}
	}
}
