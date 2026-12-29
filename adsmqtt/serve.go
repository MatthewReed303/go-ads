// SPDX-License-Identifier: MIT

package adsmqtt

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/server"
)

// Server is a [server.Server] or a [server.Router].
type Server interface{ Serve(net.Listener) error }

const (
	firstWait = time.Second
	lastWait  = 30 * time.Second
)

// Serve serves a device on the network until it is closed or ctx ends. The NetID of cfg is
// that of the device, and the device lets in the clients of [server.WithPeer].
//
// A broker keeps no request for a device that is not there yet: the client gets no answer to
// it. The event [Connected] says that this device has subscribed.
//
// The first connection to the broker has to succeed. When it is lost later, Serve connects
// again. All clients start anew then: nothing is kept for them, and nothing is sent again.
func Serve(ctx context.Context, cfg Config, s Server) error {
	cfg, err := cfg.prepare()
	if err != nil {
		return err
	}
	ln, err := cfg.listen(ctx)
	if err != nil {
		return err
	}
	for {
		stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
		err := s.Serve(ln)
		stop()
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case !errors.Is(err, errBroker):
			return err
		}
		for wait := firstWait; ; wait = min(2*wait, lastWait) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
			if ln, err = cfg.listen(ctx); err == nil {
				break
			}
			cfg.tell(note{Event: Event{Kind: Lost, Reason: err.Error()}})
		}
	}
}

// errBroker ends a listener. A server gives a listener up only when it is closed.
var errBroker = fmt.Errorf("ads over mqtt: the listener has ended: %w", net.ErrClosed)

// Listen connects to the broker, and returns a listener for [server.Server.Serve]. Each
// client is a connection of its own, which is a [server.PeerConn]. The listener ends with the
// connection to the broker; [Serve] makes another one.
func Listen(ctx context.Context, cfg Config) (net.Listener, error) {
	cfg, err := cfg.prepare()
	if err != nil {
		return nil, err
	}
	return cfg.listen(ctx)
}

type listener struct {
	s        *station
	accept   chan *conn
	online   message
	farewell message
	waits    atomic.Bool // a document waits for its turn to be said again

	mu    sync.Mutex
	conns map[ams.NetID]*conn
	known map[ams.NetID]bool // whose document was answered
}

// maxKnown is how many stations a device answers that does not leave its document.
const maxKnown = 1024

func (c Config) listen(ctx context.Context) (net.Listener, error) {
	topic := c.Network + "/" + c.NetID.String() + "/" + topicInfo
	l := &listener{accept: make(chan *conn, c.Limits.Peers), conns: map[ams.NetID]*conn{}, known: map[ams.NetID]bool{},
		online:   message{topic: topic, data: document(c.Name, true), retain: !c.NoRetain},
		farewell: message{topic: topic, data: document(c.Name, false), retain: !c.NoRetain}}
	s, err := join(ctx, c, &l.farewell)
	if err != nil {
		return nil, err
	}
	l.s = s
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	if err := s.receive(ctx, l.frame); err != nil {
		_ = l.Close()
		return nil, err
	}
	if err := s.watch(ctx, l.document); err != nil {
		s.limited(err)
	}
	if err := s.publish(ctx, l.online); err != nil {
		_ = l.Close()
		return nil, fmt.Errorf("ads over mqtt: publish the document: %w", err)
	}
	s.notes.put(note{Event: Event{Kind: Connected}})
	go func() {
		<-s.done
		l.endAll()
	}()
	return l, nil
}

// peer returns the connection of a sender, which it makes for a new one, or why there is
// none for it.
func (l *listener) peer(id ams.NetID) (c *conn, refused string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if c = l.conns[id]; c != nil {
		return c, ""
	}
	if len(l.conns) >= l.s.cfg.Limits.Peers {
		return nil, "too many clients"
	}
	c = newConn(l.s, id, nil)
	c.accepted, c.close = true, func(<-chan struct{}) error { l.forget(id, c); return nil }
	select {
	case l.accept <- c:
		l.conns[id] = c
		return c, ""
	default: // connections that have ended wait to be accepted
		return nil, "too many new clients"
	}
}

// frame gives a frame to the connection of its sender.
func (l *listener) frame(h ams.Header, frame []byte) {
	c, refused := l.peer(h.Source.NetID)
	if c == nil {
		l.s.drop(h.Source, becausePeers, refused)
		return
	}
	if !c.put(frame) {
		l.s.drop(h.Source, becauseQueue, "the queue is full")
	}
}

func (l *listener) forget(id ams.NetID, c *conn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conns[id] == c {
		delete(l.conns, id)
	}
}

// document handles what a station says about itself.
func (l *listener) document(about Station, retained, restarted bool) {
	if about.NetID == l.s.cfg.NetID {
		if !about.Online && !retained { // a late will of the program before this one
			l.say()
		}
		return
	}
	c, answer := l.heard(about, retained)
	if answer {
		l.say()
	}
	if c != nil && !retained && (!about.Online || restarted) {
		l.s.notes.put(note{Event: peerGone(about)})
		c.gone()
	}
}

func peerGone(about Station) Event {
	e := Event{Kind: PeerGone, Source: ams.Addr{NetID: about.NetID}}
	if about.Online {
		e.Reason = "it seems to have started again"
	}
	return e
}

// say publishes the document without waiting: the library waits for its caller. While one
// waits for its turn, it is the answer to every other reason to say the same: there are two
// goroutines at most, one that publishes and one that waits.
func (l *listener) say() {
	if !l.waits.CompareAndSwap(false, true) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), l.s.cfg.Timeout)
		defer cancel()
		var once sync.Once
		turn := func() { once.Do(func() { l.waits.Store(false) }) }
		defer turn()                         // without a turn, too
		_ = l.s.sayThen(ctx, l.online, turn) // when it fails, the connection has ended or will
	}()
}

func (l *listener) endAll() {
	for _, c := range l.all() {
		c.gone()
	}
}

// all returns the connections of now.
func (l *listener) all() []*conn {
	l.mu.Lock()
	defer l.mu.Unlock()
	all := make([]*conn, 0, len(l.conns))
	for _, c := range l.conns {
		all = append(all, c)
	}
	return all
}

// heard notes what a station says of itself, and returns its connection, if it has one,
// and whether to answer it with what this one is.
func (l *listener) heard(about Station, retained bool) (c *conn, answer bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, known := l.conns[about.NetID], l.known[about.NetID]
	if !about.Online {
		delete(l.known, about.NetID)
	}
	answer = about.Online && !retained && !known && l.s.cfg.NoRetain && len(l.known) < maxKnown
	if answer { // once, so that two devices do not answer each other for ever
		l.known[about.NetID] = true
	}
	return c, answer
}

// Accept implements [net.Listener].
func (l *listener) Accept() (net.Conn, error) {
	select {
	case <-l.s.done:
		return nil, errBroker
	default:
	}
	select {
	case c := <-l.accept:
		return c, nil
	case <-l.s.done:
		return nil, errBroker
	}
}

// Close implements [net.Listener]. It returns after the function of Events has returned
// for the last event of the listener, or with [ErrEventsRunning] when that takes longer
// than [EventsPatience].
func (l *listener) Close() error { return l.shut(nil) }

// shut is Close with the time that this call has for the function of Events.
func (l *listener) shut(hurry <-chan struct{}) error {
	select {
	case <-l.s.done:
		return l.s.notes.wait(l.s.cfg.patience(), hurry)
	default:
		return l.s.leave(&l.farewell, hurry)
	}
}

// CloseContext is Close that waits for the function of Events no longer than until
// ctx ends: [ErrEventsRunning] comes then at once. Shutdown of a server closes with it.
func (l *listener) CloseContext(ctx context.Context) error { return l.shut(ctx.Done()) }

// Addr implements [net.Listener].
func (l *listener) Addr() net.Addr {
	return addr(l.s.cfg.Network + "/" + l.s.cfg.NetID.String())
}

var _ server.PeerConn = (*conn)(nil)
