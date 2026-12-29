// SPDX-License-Identifier: MIT

package adsmqtt

import (
	"context"
	"log/slog"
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
	cfg  Config
	done chan struct{} // every function has returned

	mu     sync.Mutex
	ch     chan note
	closed bool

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
	for e := range n.ch {
		n.log(e)
		n.tell(e.Event)
	}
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

func (n *notes) log(e note) {
	l := n.cfg.Logger
	if l == nil {
		return
	}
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
		now := time.Now()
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
	<-n.done
}
