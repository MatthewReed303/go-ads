// SPDX-License-Identifier: MIT

package adsmqtt

import (
	"context"
	"errors"
	"io"
	"net"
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
	c := newConn(s, ams.NetID{2}, func() error { ends++; return nil })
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
	c := newConn(s, ams.NetID{2}, func() error { return nil })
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
	c, lost := newConn(testStation(), ams.NetID{2}, func() error { return nil }), errors.New("not connected")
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

// A function of Events that returns just when the time of Close is over is no function
// that still runs.
func TestSettleAfterTheFunctionReturned(t *testing.T) {
	n := &notes{done: make(chan struct{})}
	if err := n.settle(); !errors.Is(err, ErrEventsRunning) || !n.quiet {
		t.Error(err)
	}
	close(n.done)
	if err := n.settle(); err != nil {
		t.Error(err)
	}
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
	peer = newConn(s, ams.NetID{2}, func() error { return nil })
	peer.accepted = true
	for range 3 {
		s.notes.put(note{Event: Event{Kind: Dropped}})
	}
	s.notes.stop()
	if err := s.notes.wait(time.Minute); err != nil || told != 3 {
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
	c := newConn(s, ams.NetID{2}, func() error { return s.notes.wait(time.Hour) })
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
