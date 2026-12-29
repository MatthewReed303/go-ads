// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
)

// L15: Shutdown takes no new connection and no new request, lets the request that runs have
// its answer, and then closes.
func TestShutdown(t *testing.T) {
	var log logged
	run(t, []server.Option{server.WithLogger(log.logger())}, func(t *testing.T, b *bench) {
		ctx := t.Context()
		gate := make(chan struct{})
		must(t, b.HandleRead(0x4040, func(context.Context, server.Request) ([]byte, error) { <-gate; return []byte{7}, nil }))
		busy, idle := dial(t, b, client.WithRequestTimeout(time.Minute)), dial(t, b)
		if _, err := idle.State(ctx); err != nil {
			t.Fatal(err)
		}
		type result struct {
			data []byte
			err  error
		}
		answer, shut := make(chan result, 1), make(chan error, 2)
		go func() { data, err := busy.Read(ctx, 0x4040, 0, 1); answer <- result{data, err} }()
		synctest.Wait()
		for range 2 { // it may be called more than once
			go func() { shut <- b.Shutdown(context.Background()) }()
		}
		time.Sleep(time.Second)
		synctest.Wait()
		select {
		case err := <-shut:
			t.Fatal("it did not wait for the request:", err)
		default:
		}
		// The connection without a request is closed, the other one stays.
		if _, err := idle.State(ctx); !errors.Is(err, client.ErrNotSent) {
			t.Errorf("on the idle connection: %v", err)
		}
		if s := b.Stats(); s.Connections != 1 || s.Handlers != 1 {
			t.Errorf("%+v", s)
		}
		// A new connection is closed at once, and a new request is refused as one for nobody.
		if _, err := client.Dial(ctx, "plc", client.WithDialer(b.ln.Dialer("192.0.2.20:5009"))); err == nil {
			// The listener is closed: the pipe of the test still takes the connection, or not.
			t.Log("the listener took a connection")
		}
		_, err := busy.State(ctx)
		code(t, "a request during the shutdown", err, adscodec.CodeTargetPortNotFound)
		if errors.Is(err, client.ErrOutcomeUnknown) {
			t.Error("the client cannot tell that it was not carried out")
		}
		close(gate)
		if r := <-answer; r.err != nil || len(r.data) != 1 || r.data[0] != 7 {
			t.Errorf("the request that ran: %v, %v", r.data, r.err)
		}
		for range 2 {
			if err := <-shut; err != nil {
				t.Error(err)
			}
		}
		if s := b.Stats(); s.Connections != 0 {
			t.Errorf("%+v", s)
		}
		if err := b.Shutdown(ctx); err != nil { // and after it has ended
			t.Error(err)
		}
		if err := b.Serve(b.ln); !errors.Is(err, server.ErrClosed) {
			t.Error(err)
		}
	})
	records, text := log.records(t)
	if with(records, "ads server: shutting down", nil) == nil || with(records, "ads server: closed", nil) == nil {
		t.Error(text)
	}
}

// When its context ends first, Shutdown closes what is left and says so.
func TestShutdownCutShort(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		gate := make(chan struct{})
		defer close(gate)
		must(t, b.HandleRead(0x4040, func(context.Context, server.Request) ([]byte, error) { <-gate; return nil, nil }))
		d := dial(t, b, client.WithRequestTimeout(time.Minute))
		failed := make(chan error, 1)
		go func() { _, err := d.Read(t.Context(), 0x4040, 0, 1); failed <- err }()
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		start := time.Now()
		if err := b.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Second {
			t.Errorf("%v after %v", err, time.Since(start))
		}
		if err := <-failed; !errors.Is(err, client.ErrOutcomeUnknown) {
			t.Error(err)
		}
		if s := b.Stats(); s.Connections != 0 {
			t.Errorf("%+v", s)
		}
	})
}

// Close ends a Shutdown that waits.
func TestShutdownAndClose(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		gate := make(chan struct{})
		defer close(gate)
		must(t, b.HandleRead(0x4040, func(context.Context, server.Request) ([]byte, error) { <-gate; return nil, nil }))
		d := dial(t, b, client.WithRequestTimeout(time.Minute))
		go func() { _, _ = d.Read(t.Context(), 0x4040, 0, 1) }()
		synctest.Wait()
		shut := make(chan error, 1)
		go func() { shut <- b.Shutdown(context.Background()) }()
		synctest.Wait()
		must(t, b.Close())
		if err := <-shut; err != nil {
			t.Error(err)
		}
	})
}

// A server that never served, and one without connections, are shut down at once.
func TestShutdownIdle(t *testing.T) {
	s, err := server.New(plc)
	must(t, err)
	must(t, s.Shutdown(t.Context()))
	<-s.Done()
	run(t, nil, func(t *testing.T, b *bench) {
		must(t, b.Shutdown(t.Context()))
	})
}

// A router waits for the answer of a device on another machine, and of a program.
func TestShutdownRouter(t *testing.T) {
	atDevice(t, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, nil, func(t *testing.T, g gateway, d *server.Server) {
		gate := make(chan struct{})
		must(t, d.HandleRead(0x4040, func(context.Context, server.Request) ([]byte, error) { <-gate; return []byte{7}, nil }))
		c := g.dial(t, source, client.WithRequestTimeout(time.Minute))
		defer shut(t, c)
		answer, down := make(chan error, 1), make(chan error, 1)
		go func() { _, err := c.Device(far).Read(t.Context(), 0x4040, 0, 1); answer <- err }()
		synctest.Wait()
		go func() { down <- g.Shutdown(context.Background()) }()
		time.Sleep(time.Second)
		synctest.Wait()
		select {
		case err := <-down:
			t.Fatal("it did not wait:", err)
		default:
		}
		close(gate)
		if err := <-answer; err != nil {
			t.Error(err)
		}
		if err := <-down; err != nil {
			t.Error(err)
		}
	})
	withLocal(t, nil, func(t *testing.T, r localRouter) {
		gate := make(chan struct{})
		program := device(t, helper, 7)
		must(t, program.HandleRead(0x4040, func(context.Context, server.Request) ([]byte, error) { <-gate; return []byte{7}, nil }))
		reg := r.serve(t, program)
		defer func() { _ = reg.Close() }()
		c := r.client(t)
		defer shut(t, c)
		answer, down := make(chan error, 1), make(chan error, 1)
		go func() { _, err := c.Device(helper).Read(t.Context(), 0x4040, 0, 1); answer <- err }()
		synctest.Wait()
		go func() { down <- r.Shutdown(context.Background()) }()
		time.Sleep(time.Second)
		synctest.Wait()
		select {
		case err := <-down:
			t.Fatal("it did not wait:", err)
		default:
		}
		close(gate)
		if err := <-answer; err != nil {
			t.Error(err)
		}
		if err := <-down; err != nil {
			t.Error(err)
		}
	})
}

// timed is a listener that waits for something when it closes, as that of package
// adsmqtt does for application code, and takes a context for how long.
type timed struct {
	net.Listener
	with chan context.Context
}

func (l timed) CloseContext(ctx context.Context) error {
	select {
	case l.with <- ctx:
	default:
	}
	return l.Close()
}

// Shutdown closes such a listener with its context, so that the end in order takes
// no longer than that. Close has no context, and closes it as any other.
func TestShutdownClosesListenerWithItsContext(t *testing.T) {
	type key struct{}
	for name, end := range map[string]func(*server.Server) error{
		"Shutdown": func(s *server.Server) error {
			return s.Shutdown(context.WithValue(t.Context(), key{}, "of Shutdown"))
		},
		"Close": (*server.Server).Close,
	} {
		s, err := server.New(plc)
		if err != nil {
			t.Fatal(err)
		}
		inner, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ln := timed{inner, make(chan context.Context, 1)}
		served := make(chan error, 1)
		go func() { served <- s.Serve(ln) }()
		c, err := net.Dial("tcp", inner.Addr().String()) // it serves when this is taken
		if err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
		for st := s.Stats(); st.Accepted+st.Refused == 0; st = s.Stats() {
			time.Sleep(time.Millisecond)
		}
		if err := end(s); err != nil {
			t.Error(name, err)
		}
		if err := <-served; !errors.Is(err, server.ErrClosed) {
			t.Error(name, err)
		}
		select {
		case ctx := <-ln.with:
			if name != "Shutdown" || ctx.Value(key{}) == nil {
				t.Errorf("%s closed the listener with %v", name, ctx)
			}
		default:
			if name == "Shutdown" {
				t.Error("Shutdown closed the listener without its context")
			}
		}
	}
}

// patient is a listener that has stopped at once when it is closed, and that has something
// to wait for until then.
type patient struct {
	*pipe.Listener
	over chan struct{}
}

func (l patient) CloseContext(ctx context.Context) error {
	err := l.Close()
	select {
	case <-l.over:
	case <-ctx.Done():
	}
	return err
}

// Another Shutdown waits for the one that closes the listeners, until its own context
// ends or Close is called.
func TestShutdownWaitsForTheListenersOfAnother(t *testing.T) {
	for name, tt := range map[string]struct {
		within, took time.Duration
		closes       bool
	}{
		"in time":     {time.Minute, 5 * time.Second, false},
		"not in time": {time.Second, time.Second, false}, // no request is cut short: no error
		"closed":      {time.Minute, 2 * time.Second, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, err := server.New(plc)
				must(t, err)
				ln := patient{pipe.Listen("192.0.2.10:48898"), make(chan struct{})}
				go func() { _ = s.Serve(ln) }()
				synctest.Wait()
				time.AfterFunc(5*time.Second, func() { close(ln.over) })
				start := time.Now()
				first := make(chan error, 1)
				go func() { first <- s.Shutdown(context.Background()) }()
				synctest.Wait()
				if tt.closes {
					time.AfterFunc(2*time.Second, func() { _ = s.Close() })
				}
				ctx, cancel := context.WithTimeout(t.Context(), tt.within)
				defer cancel()
				if err := s.Shutdown(ctx); err != nil || time.Since(start) != tt.took {
					t.Errorf("%v after %v, want %v", err, time.Since(start), tt.took)
				}
				must(t, <-first)
				<-s.Done()
			})
		})
	}
}
