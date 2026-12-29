// SPDX-License-Identifier: MIT

package adsmqtt

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-ads/ams"
)

func testStation() *station {
	cfg := Config{Network: "Line1", NetID: ams.NetID{1}, Limits: Limits{FrameData: 100, Queue: 100}, Events: func(Event) {}, Counters: new(Counters)}
	return &station{cfg: cfg, done: make(chan struct{}), notes: &notes{cfg: cfg, closed: true}} // nobody listens
}

// A frame that comes when the connection has just ended is forgotten, and not counted.
func TestPutAfterEnd(t *testing.T) {
	s := testStation()
	ends := 0
	c := newConn(s, ams.NetID{2}, func(<-chan struct{}) error { ends++; return nil })
	if !c.put(make([]byte, 40)) || s.queued.Load() != 40 {
		t.Error(s.queued.Load())
	}
	c.gone()
	c.gone()
	if !c.put(make([]byte, 40)) || s.queued.Load() != 0 || ends != 1 {
		t.Error(s.queued.Load(), ends)
	}
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Error(err)
	}
}

// A frame whose time is over is not given to the broker any more.
func TestWriteTooLate(t *testing.T) {
	s := testStation() // it has no connection: to publish would be a panic
	c := newConn(s, ams.NetID{2}, func(<-chan struct{}) error { return nil })
	if err := c.SetWriteDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	h := ams.Header{Source: ams.Addr{NetID: s.cfg.NetID}, Target: ams.Addr{NetID: ams.NetID{2}}}
	if _, err := c.Write(tcpFrame(h.Append(nil))); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
}

// Connections that ended before the server took them fill the queue of new ones.
func TestNotAccepted(t *testing.T) {
	s := testStation()
	s.cfg.Limits.Peers = 1
	l := &listener{s: s, accept: make(chan *conn, 1), conns: map[ams.NetID]*conn{}}
	h := ams.Header{Source: ams.Addr{NetID: ams.NetID{2}}}
	l.frame(h, make([]byte, 38))
	l.conns[h.Source.NetID].gone()
	l.frame(h, make([]byte, 38))
	if len(l.conns) != 0 || s.dropped.Load() != 1 {
		t.Error(len(l.conns), s.dropped.Load())
	}
}

func TestNetIDOf(t *testing.T) {
	s := testStation()
	for topic, ok := range map[string]bool{
		"Line1/1.2.3.4.1.1/info": true, "Line2/1.2.3.4.1.1/info": false, "Line1/1.2.3.4.1.1/ams": false, "Line1/x/info": false,
	} {
		if id, got := s.netIDOf(topic, topicInfo); got != ok || ok && id != (ams.NetID{1, 2, 3, 4, 1, 1}) {
			t.Error(topic, id, got)
		}
	}
}

func TestMessageFor(t *testing.T) {
	if _, _, err := testStation().messageFor(make([]byte, 10)); err == nil {
		t.Error("a frame without a header")
	}
}

// A device hears its own last word. It does not say after it that it is there.
func TestNothingAfterTheLastWord(t *testing.T) {
	s := &station{saying: make(chan struct{}, 1)}
	s.leaving.Store(true)
	if err := s.say(t.Context(), message{}); !errors.Is(err, errStopped) {
		t.Error(err)
	}
	s.saying <- struct{}{} // another document is on its way, and does not get there
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.say(ctx, message{acked: true}); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

func TestWhy(t *testing.T) {
	c, lost := newConn(testStation(), ams.NetID{2}, func(<-chan struct{}) error { return nil }), errors.New("not connected")
	if err := c.why(lost); !errors.Is(err, lost) {
		t.Error(err)
	}
	c.gone()
	if err := c.why(lost); !errors.Is(err, io.EOF) {
		t.Error(err)
	}
	if err := c.why(nil); err != nil {
		t.Error(err)
	}
}

// A Close that gives up says that the function still runs when a call is made then, and
// not when none is: no call begins after it.
func TestSettle(t *testing.T) {
	n := &notes{done: make(chan struct{}), calling: true}
	if err := n.settle(); !errors.Is(err, ErrEventsRunning) || !n.quiet {
		t.Error(err)
	}
	n.finish()
	if err := n.settle(); err != nil || n.begin() {
		t.Error(err)
	}
}

// A Close gives up while a call of the logger or of the function is about to be made.
// Either the call had begun for it: then it is the one call that the Close reports, and
// it is made. Or it had not: then the Close reports none, and none is made. No call
// begins that a Close did not report.
func TestCallAndCloseAtTheSameTime(t *testing.T) {
	for _, logs := range []bool{false, true} {
		s := testStation()
		var told, logged atomic.Int32
		about, goOn := make(chan struct{}, 8), make(chan struct{})
		s.cfg.Events = func(Event) { told.Add(1) }
		s.cfg.beforeCall = func() {
			about <- struct{}{}
			<-goOn
		}
		if logs {
			s.cfg.Logger = slog.New(counting{&logged})
		}
		s.notes = newNotes(s.cfg)
		for range 3 {
			s.notes.put(note{Event: Event{Kind: Connected}})
		}
		s.notes.stop()
		<-about // the first call is about to be made: of the logger, which may be none
		if err := s.notes.wait(time.Millisecond, nil); !errors.Is(err, ErrEventsRunning) {
			t.Errorf("a Close that gives up when a call has begun: %v", err)
		}
		close(goOn)
		<-s.notes.done
		// The call that had begun was made, and nothing after it: with a logger the
		// function was not called for that event, without one it was that call.
		want := [2]int32{0, 1}
		if !logs {
			want = [2]int32{1, 0}
		}
		if got := [2]int32{told.Load(), logged.Load()}; got != want {
			t.Errorf("with a logger %t: %d calls of the function and %d of the logger after the Close", logs, got[0], got[1])
		}
		if err := s.notes.wait(time.Hour, nil); err != nil {
			t.Errorf("a Close after the call returned: %v", err)
		}
	}
	// And the other way round: the Close gives up between two calls.
	s := testStation()
	var told atomic.Int32
	first, goOn := make(chan struct{}), make(chan struct{})
	s.cfg.Events = func(Event) {
		if told.Add(1) == 1 {
			close(first)
			<-goOn
		}
	}
	s.notes = newNotes(s.cfg)
	for range 50 {
		s.notes.put(note{Event: Event{Kind: Connected}})
	}
	s.notes.put(note{Event: Event{Kind: Lost}})
	<-first
	done := make(chan error)
	go func() { done <- s.notes.wait(time.Hour, goOn) }() // it gives up when the call returns
	close(goOn)
	err := <-done
	before := told.Load()
	s.notes.stop()
	<-s.notes.done
	// Some calls can have been made before it gave up. After it only the one that had
	// begun by then can still arrive, and that is what the error says.
	most := before
	if err != nil {
		most++
	}
	if n := told.Load(); n > most {
		t.Errorf("%d calls, %d before the Close returned, and it said: %v", n, before, err)
	}
}

// counting is a logger that counts its records.
type counting struct{ n *atomic.Int32 }

func (c counting) Enabled(context.Context, slog.Level) bool { return true }
func (c counting) Handle(context.Context, slog.Record) error {
	c.n.Add(1)
	return nil
}
func (c counting) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c counting) WithGroup(string) slog.Handler      { return c }

// The time that a Close has for the function of Events is that of this Close. One with
// a context that has ended, of the connection of one peer of a listener, takes nothing
// from the Close of the listener that comes later; and one of a connection that another
// goroutine closes with more time returns when its own context ends.
func TestPatienceIsThatOfTheCall(t *testing.T) {
	s := testStation()
	entered, release := make(chan struct{}), make(chan struct{})
	s.cfg.Events = func(Event) {
		close(entered)
		<-release
	}
	s.notes = newNotes(s.cfg)
	s.notes.put(note{Event: Event{Kind: Connected}})
	<-entered
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	peer := newConn(s, ams.NetID{2}, func(<-chan struct{}) error { return nil })
	peer.accepted = true
	if err := peer.CloseContext(ended); err != nil {
		t.Error("the connection of a peer:", err)
	}
	own := newConn(s, ams.NetID{}, func(hurry <-chan struct{}) error { return s.notes.wait(time.Hour, hurry) })
	first := make(chan error, 1)
	go func() { first <- own.Close() }() // with the time of a Close
	for !own.isEnded() {
		time.Sleep(time.Millisecond)
	}
	if err := own.CloseContext(ended); !errors.Is(err, ErrEventsRunning) {
		t.Error("a second Close, with a context that has ended:", err)
	}
	select {
	case err := <-first:
		t.Error("the first Close returned with the second:", err)
	case <-time.After(50 * time.Millisecond):
	}
	time.AfterFunc(50*time.Millisecond, func() { close(release) })
	s.notes.stop()
	if err := <-first; err != nil {
		t.Error("the first Close, for a function that returned in its time:", err)
	}
}

func (c *conn) isEnded() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err != nil
}

// The function of Events of a listener closes the connection of one peer. The
// listener goes on, and the function is told what happens to it afterwards.
func TestEventsAfterTheFunctionClosedAPeer(t *testing.T) {
	s := testStation()
	told := 0
	var peer *conn
	s.cfg.Events = func(Event) {
		if told++; told == 1 {
			if err := peer.Close(); err != nil {
				t.Error(err)
			}
		}
	}
	s.notes = newNotes(s.cfg)
	peer = newConn(s, ams.NetID{2}, func(<-chan struct{}) error { return nil })
	peer.accepted = true
	for range 3 {
		s.notes.put(note{Event: Event{Kind: Dropped}})
	}
	s.notes.stop()
	if err := s.notes.wait(time.Minute, nil); err != nil || told != 3 {
		t.Errorf("the function was told %d of 3 events: %v", told, err)
	}
	if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
		t.Error(err)
	}
}

// A connection closes with a context as a listener does: the function of Events has
// until the context ends, and the patience of a Close at most.
func TestCloseContextOfAConnection(t *testing.T) {
	s := testStation()
	release := make(chan struct{})
	entered := make(chan struct{})
	s.cfg.Events = func(Event) {
		close(entered)
		<-release
	}
	s.notes = newNotes(s.cfg)
	s.notes.put(note{Event: Event{Kind: Connected}})
	<-entered
	c := newConn(s, ams.NetID{2}, func(hurry <-chan struct{}) error { return s.notes.wait(time.Hour, hurry) })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := c.CloseContext(ctx); !errors.Is(err, ErrEventsRunning) {
		t.Error(err)
	}
	if err := c.CloseContext(t.Context()); !errors.Is(err, ErrEventsRunning) { // again: it does not wait again
		t.Error(err)
	}
	close(release)
	s.notes.stop()
	<-s.notes.done
}
