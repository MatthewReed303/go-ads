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
