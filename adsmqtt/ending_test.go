// SPDX-License-Identifier: MIT

package adsmqtt_test

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adsmqtt"
	"github.com/otfabric/go-ads/capture"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// An end in order has until its context ends, also for a function of Events that does
// not return: CloseContext, with which Shutdown of a client and of a server close, does
// not wait for it for as long as a Close does.
func TestCloseContextWithEventsThatDoNotReturn(t *testing.T) {
	b := startBroker(t)
	release := make(chan struct{})
	var told atomic.Int32
	m := new(adsmqtt.Counters)
	stuck := func(adsmqtt.Event) {
		told.Add(1)
		<-release
	}
	const patience, soon = time.Hour, 50 * time.Millisecond
	within := func(what string, f func(ctx context.Context) error, want error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), soon)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- f(ctx) }()
		select {
		case err := <-done:
			if !errors.Is(err, want) {
				t.Errorf("%s: %v", what, err)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%s waits for the function of Events after its context has ended", what)
		}
	}

	other := b.config(otherID).WithEventsPatience(patience)
	other.Events, other.Counters = stuck, m
	ln, err := adsmqtt.Listen(t.Context(), other)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the first event of the listener", func() bool { return told.Load() == 1 })
	within("CloseContext of a listener", ln.(interface{ CloseContext(context.Context) error }).CloseContext, adsmqtt.ErrEventsRunning)
	if err := ln.Close(); !errors.Is(err, adsmqtt.ErrEventsRunning) { // again: it does not wait again
		t.Error(err)
	}
	// With a context that has ended, it does not wait for the broker either.
	again, err := adsmqtt.Listen(t.Context(), other)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the first event of the second listener", func() bool { return told.Load() == 2 })
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	start := time.Now()
	if err := again.(interface{ CloseContext(context.Context) error }).CloseContext(ended); !errors.Is(err, adsmqtt.ErrEventsRunning) {
		t.Error(err)
	}
	if took := time.Since(start); took > 200*time.Millisecond {
		t.Errorf("CloseContext with a context that has ended took %v", took)
	}
	close(release)
	eventually(t, "their ends, which are not delivered", func() bool { return m.Stats().EventsDropped == 2 })
	if n := told.Load(); n != 2 {
		t.Errorf("the function of Events was called %d times", n)
	}
}

// held is a log handler that does not return until it is released.
type held struct {
	slog.Handler
	entered, release chan struct{}
}

func (held) Enabled(context.Context, slog.Level) bool { return true }

func (h held) Handle(context.Context, slog.Record) error {
	select {
	case h.entered <- struct{}{}:
	default:
	}
	<-h.release
	return nil
}

// The logger is asked before the function of Events. When it returns after a Close has
// given up on it, the function is not called for that event either: none is called
// after a Close has returned.
func TestNoEventAfterCloseWithALoggerThatIsSlow(t *testing.T) {
	b := startBroker(t)
	h := held{slog.DiscardHandler, make(chan struct{}, 1), make(chan struct{})}
	var told atomic.Int32
	m := new(adsmqtt.Counters)
	cfg := b.config(plcID).WithEventsPatience(20 * time.Millisecond)
	cfg.Logger, cfg.Counters = slog.New(h), m
	cfg.Events = func(adsmqtt.Event) { told.Add(1) }
	ln, err := adsmqtt.Listen(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	<-h.entered
	if err := ln.Close(); !errors.Is(err, adsmqtt.ErrEventsRunning) {
		t.Error(err)
	}
	close(h.release)
	// Both events are counted as not delivered: that it is connected, and that it ended.
	eventually(t, "the events that were not delivered", func() bool { return m.Stats().EventsDropped == 2 })
	if n := told.Load(); n != 0 {
		t.Errorf("the function of Events was called %d times after Close had returned", n)
	}
}

// Shutdown of a client and of a server has the time of its context also when the function
// of Events does not return, and that function may read the counters of the server.
func TestShutdownWithEventsThatDoNotReturn(t *testing.T) {
	b := startBroker(t)
	release := make(chan struct{})
	const soon = 100 * time.Millisecond
	ends := func(what string, shutdown func(context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), soon)
		defer cancel()
		done := make(chan struct{})
		go func() { defer close(done); _ = shutdown(ctx) }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatalf("Shutdown of %s waits for the function of Events after its context has ended", what)
		}
	}

	s, err := server.New(plc, server.WithPeer(clientID))
	if err != nil {
		t.Fatal(err)
	}
	served, ready := make(chan struct{}), make(chan struct{})
	cfg := b.config(plcID).WithEventsPatience(time.Hour)
	cfg.Events = func(e adsmqtt.Event) {
		_ = s.Stats() // it takes the lock of the server
		if e.Kind == adsmqtt.Connected {
			close(ready)
		} else if e.Kind == adsmqtt.Lost {
			<-release
		}
	}
	go func() { defer close(served); _ = adsmqtt.Serve(t.Context(), cfg, s) }()
	<-ready

	of := b.config(clientID).WithEventsPatience(time.Hour)
	of.Events = func(e adsmqtt.Event) {
		if e.Kind == adsmqtt.Lost {
			<-release
		}
	}
	c, err := adsmqtt.Dial(t.Context(), of)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Device(plc).State(t.Context()); err != nil {
		t.Error(err)
	}
	ends("a client", c.Shutdown)
	ends("a server", s.Shutdown)
	close(release) // Serve waits for the function as a Close does
	select {
	case <-served:
	case <-time.After(30 * time.Second):
		t.Fatal("Serve does not end")
	}
}

// A recorder has the requests and the answers of a client at a broker.
func TestRecorder(t *testing.T) {
	b := startBroker(t)
	serve(t, b.config(plcID))
	r := capture.NewRecorder(0)
	c := dial(t, b.config(clientID), client.WithRecorder(r))
	if v, err := client.Read[int16](t.Context(), c.Device(plc), "Main.x"); err != nil || v != 7 {
		t.Errorf("%d, %v", v, err)
	}
	if err := c.Shutdown(t.Context()); err != nil {
		t.Error(err)
	}
	all := r.Recording()
	if len(all.Exchanges) == 0 || !all.Quality.Complete() {
		t.Errorf("%d exchanges, %+v", len(all.Exchanges), all.Quality)
	}
	for _, x := range all.Exchanges {
		if x.Client.NetID != clientID || x.Device != plc {
			t.Errorf("%v asked %v", x.Client, x.Device)
		}
	}
}
