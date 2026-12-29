// SPDX-License-Identifier: MIT

package adsmqtt

import (
	"context"
	"errors"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// Counters counts what the connections with it in their [Config] do. The zero value is
// ready, and one can be in several configurations. Nothing in it has a label, and no name
// comes from a peer.
type Counters struct {
	connections, lost, sent, received, dropped, queueFull, peersGone, limited atomic.Uint64
	eventsDropped, panics                                                     atomic.Uint64
}

// Stats is what a [Counters] has counted.
type Stats struct {
	Connections uint64 `json:"connections"` // to the broker that were set up; for a session or [Serve], those after the first are made again
	Lost        uint64 `json:"lost"`        // of them, ended by the broker or the network and not by a Close
	Sent        uint64 `json:"sent"`        // frames given to the broker
	Received    uint64 `json:"received"`    // frames given to the client or the server
	Dropped     uint64 `json:"dropped"`     // messages that were not: see the event Dropped
	QueueFull   uint64 `json:"queueFull"`   // of them, because of Limits.Queue or Limits.Peers
	PeersGone   uint64 `json:"peersGone"`   // stations that left or started again while they were in use
	Limited     uint64 `json:"limited"`     // times that the broker allowed less than wanted

	EventsDropped uint64 `json:"eventsDropped"` // events and log records that had no room, as their function was slow
	Panics        uint64 `json:"panics"`        // of the function of Events
}

// Stats returns the counters. A nil Counters has none.
func (m *Counters) Stats() Stats {
	if m == nil {
		return Stats{}
	}
	return Stats{Connections: m.connections.Load(), Lost: m.lost.Load(), Sent: m.sent.Load(), Received: m.received.Load(), Dropped: m.dropped.Load(),
		QueueFull: m.queueFull.Load(), PeersGone: m.peersGone.Load(), Limited: m.limited.Load(), EventsDropped: m.eventsDropped.Load(), Panics: m.panics.Load()}
}

// add counts. A configuration that was prepared always has a Counters.
func (m *Counters) add(c *atomic.Uint64) { c.Add(1) }

// What a message was dropped for, as the log says it. An event has more words.
const (
	becauseRetained = "retained"
	becauseNoFrame  = "no frame"
	becauseOther    = "another target"
	becauseTooLong  = "frame limit"
	becauseQueue    = "queue limit"
	becausePeers    = "peer limit"
	becauseDocument = "document"
)

// note is an event on its way to the application, with what the log says about it.
type note struct {
	Event
	because string // for Dropped
	closed  bool   // for Lost: by a Close
}

// notes gives the events of one connection to the broker to the application and to the
// logger, one after the other on a goroutine of its own, so that a slow function delays
// neither the messages nor a request.
type notes struct {
	cfg    Config
	done   chan struct{} // every function has returned
	runner atomic.Uint64 // the goroutine that calls them

	mu      sync.Mutex
	ch      chan note
	closed  bool
	quiet   bool // the function of the application is not called any more
	calling bool // one of them is called now, or is about to be: see begin

	last map[string]time.Time // of a record that can come often; only run uses it
	left map[string]uint64
}

const (
	// noteRoom is how many events wait for a slow function.
	noteRoom = 64
	// noteReserve is room that only Connected and Lost use: a flood of messages that are
	// dropped does not take the place of the end of the connection.
	noteReserve = 4
)

func newNotes(cfg Config) *notes {
	n := &notes{cfg: cfg, done: make(chan struct{}), ch: make(chan note, noteRoom+noteReserve), last: map[string]time.Time{}, left: map[string]uint64{}}
	go n.run()
	return n
}

// put never waits.
func (n *notes) put(e note) {
	m := n.cfg.Counters
	switch e.Kind {
	case Connected:
		m.add(&m.connections)
	case Lost:
		if !e.closed {
			m.add(&m.lost)
		}
	case Dropped:
		m.add(&m.dropped)
		if e.because == becauseQueue || e.because == becausePeers {
			m.add(&m.queueFull)
		}
	case PeerGone:
		m.add(&m.peersGone)
	case Limited:
		m.add(&m.limited)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	reserved := e.Kind == Connected || e.Kind == Lost
	if n.closed || !reserved && len(n.ch) >= noteRoom {
		m.add(&m.eventsDropped)
		return
	}
	n.ch <- e // it has room: of those with a reserve, a connection has two
}

// stop lets nothing new in. What waits is still delivered: see done.
func (n *notes) stop() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.closed {
		n.closed = true
		close(n.ch)
	}
}

func (n *notes) run() {
	defer close(n.done)
	n.runner.Store(goroutine())
	for e := range n.ch {
		// The logger and the function are asked one after the other, and a Close can
		// have given up in between: neither is called after that.
		if n.cfg.Logger != nil && !n.call(e, false) || !n.call(e, true) {
			n.cfg.Counters.add(&n.cfg.Counters.eventsDropped)
		}
	}
}

// call calls the logger or the function of the application for e, and reports whether
// a Close had ended the calls before.
func (n *notes) call(e note, function bool) bool {
	if !n.begin() {
		return false
	}
	defer n.finish()
	if n.cfg.beforeCall != nil {
		n.cfg.beforeCall()
	}
	if function {
		n.tell(e.Event)
	} else {
		n.log(e)
	}
	return true
}

// begin notes that a call is about to be made, unless a Close has ended the calls. It
// takes the lock that settle takes: a Close that gives up finds either no call, and
// none begins after it, or the one call that it reports with ErrEventsRunning.
func (n *notes) begin() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calling = !n.quiet
	return n.calling
}

// finish notes that the call has returned.
func (n *notes) finish() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calling = false
}

// silent reports whether a Close has ended the calls.
func (n *notes) silent() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.quiet
}

// EventsPatience is how long a Close waits for the function of [Config].Events, and for
// the logger, to return.
const EventsPatience = 5 * time.Second

// ErrEventsRunning is what a Close returns when the function of [Config].Events, or
// the logger, has not returned within [EventsPatience]. The connection is closed. That
// one call may still run; neither is called again.
var ErrEventsRunning = errors.New("ads over mqtt: closed, and the function of Events has not returned")

// wait returns when every event was given to the application and its function has
// returned, and after patience or when hurry is closed at the latest, with ErrEventsRunning
// when a call runs then. hurry is that of this call alone: another Close has the time
// that it gives. Called from the function itself, it does not wait for it. In both cases
// the function is not called again, so no call begins after wait has returned: one that
// still runs then is the one that was waited for.
func (n *notes) wait(patience time.Duration, hurry <-chan struct{}) error {
	if !n.inside() && !n.silent() { // a Close that comes later does not wait again
		t := time.NewTimer(patience)
		defer t.Stop()
		select {
		case <-n.done:
			return nil
		case <-t.C:
		case <-hurry:
		}
	}
	return n.settle()
}

// settle ends the calls of the function, and says whether one still runs.
func (n *notes) settle() error {
	inside := n.inside()
	n.mu.Lock()
	defer n.mu.Unlock()
	n.quiet = true
	if n.calling && !inside {
		return ErrEventsRunning
	}
	return nil
}

// inside reports whether the caller is the function of the application, or the logger.
func (n *notes) inside() bool { return n.runner.Load() == goroutine() }

// goroutine is the number of the goroutine of the caller, as a trace of it begins:
// "goroutine 18 [running]:". Go has no other way to tell that a Close comes from inside
// a function that the Close would wait for.
func goroutine() (id uint64) {
	var b [32]byte
	for _, c := range b[len("goroutine "):runtime.Stack(b[:], false)] {
		if c < '0' || c > '9' {
			break
		}
		id = id*10 + uint64(c-'0')
	}
	return id
}

// tell calls the function of the application. A panic there loses that event only.
func (n *notes) tell(e Event) {
	defer func() {
		if recover() != nil {
			n.cfg.Counters.add(&n.cfg.Counters.panics)
			if l := n.cfg.Logger; l != nil {
				l.LogAttrs(context.Background(), slog.LevelError, "ads over mqtt: callback panicked", slog.String("callback", "events"))
			}
		}
	}()
	n.cfg.Events(e)
}

// log writes the record of e. It is called with a logger only.
func (n *notes) log(e note) {
	l := n.cfg.Logger
	level, msg, kind := slog.LevelInfo, "", ""
	var attrs []slog.Attr
	switch e.Kind {
	case Connected:
		msg = "connected"
	case Lost:
		msg, kind = "disconnected", "lost"
		if e.closed {
			kind = "closed"
		} else {
			level = slog.LevelWarn
		}
		attrs = append(attrs, slog.String("cause", kind))
	case Dropped:
		level, msg, kind = slog.LevelWarn, "message dropped", e.because
		attrs = append(attrs, slog.String("cause", kind), slog.String("netid", e.Source.NetID.String()))
	case PeerGone:
		msg = "peer gone"
		attrs = append(attrs, slog.String("netid", e.Source.NetID.String()))
	default:
		level, msg = slog.LevelWarn, "limited by the broker"
	}
	// What peers cause comes once a second for each kind, with the number of those between.
	if e.Kind == Dropped || e.Kind == PeerGone {
		now := n.cfg.clock()
		if at, ok := n.last[msg+kind]; ok && now.Sub(at) < time.Second {
			n.left[msg+kind]++
			return
		}
		n.last[msg+kind] = now
		if left := n.left[msg+kind]; left > 0 {
			attrs = append(attrs, slog.Uint64("suppressed", left))
			n.left[msg+kind] = 0
		}
	}
	attrs = append(attrs, slog.String("network", n.cfg.Network), slog.String("local", n.cfg.NetID.String()))
	l.LogAttrs(context.Background(), level, "ads over mqtt: "+msg, attrs...)
}

// tell gives one event to the application without a connection to the broker, on the
// goroutine of the caller.
func (c Config) tell(e note) {
	n := newNotes(c)
	n.put(e)
	n.stop()
	_ = n.wait(c.patience(), nil)
}
