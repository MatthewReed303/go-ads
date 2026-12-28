// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/events"
	"github.com/otfabric/go-ads/internal/handshake"
	"github.com/otfabric/go-ads/internal/transport"
)

// DefaultAddress is where ListenAndServe listens without an address.
const DefaultAddress = "127.0.0.1:48898"

// DefaultSecureAddress is the same with [WithTLS].
const DefaultSecureAddress = "127.0.0.1:8016"

// host is the network side of a [Server] or a [Router]: the listeners, the
// connections, and what bounds them. It has the devices that answer.
type host struct {
	learnedMu sync.Mutex
	learned   map[route]bool // of peers that logged in

	cfg config
	tls *handshake.Server // nil without TLS

	memory   atomic.Int64
	stats    counters
	events   *events.Queue[Event]
	handlers chan struct{} // one element for each running handler
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	wg       sync.WaitGroup // what Close waits for

	mu        sync.Mutex
	closed    bool
	joined    bool // it is of a Server in a Router
	running   int  // goroutines, handlers included
	stopped   bool // the queue of events
	nextConn  uint64
	links     map[*link]struct{}
	shaking   int // TLS handshakes that run
	listeners map[*net.Listener]struct{}
	devices   map[ams.Addr]*Server
	clients   int      // the conns of all links
	ports     *portMap // of the programs on this machine; nil without
	forwards  map[ams.NetID]*forwarding
	number    uint32 // the last one of a handle at a forwarded device; none is given twice
}

func newHost(opts []Option) (*host, error) {
	cfg := config{page: 1252, info: adscodec.DeviceInfo{Name: "go-ads"}, routes: map[route]bool{},
		handlerTimeout: 3 * time.Second, ioTimeout: 10 * time.Second, minCycle: 10 * time.Millisecond}
	for _, o := range opts {
		o(&cfg)
	}
	var err error
	if cfg.limits, err = cfg.limits.withDefaults(); err != nil {
		return nil, err
	}
	if cfg.handlerTimeout <= 0 || cfg.ioTimeout <= 0 || cfg.minCycle <= 0 {
		return nil, errors.New("ads: a timeout or cycle is not positive")
	}
	if _, err := cfg.info.Append(nil); err != nil {
		return nil, err
	}
	h := &host{cfg: cfg, handlers: make(chan struct{}, cfg.limits.Handlers), done: make(chan struct{}),
		links: map[*link]struct{}{}, listeners: map[*net.Listener]struct{}{}, devices: map[ams.Addr]*Server{}}
	if cfg.tls != nil {
		if h.tls, err = handshake.NewServer(*cfg.tls); err != nil {
			return nil, err
		}
	}
	h.ctx, h.cancel = context.WithCancel(context.Background())
	if cfg.events != nil {
		h.running++
		h.events = events.New(1024, cfg.events, h.goroutineEnded)
	}
	return h, nil
}

// ListenAndServe listens on a TCP address and serves until Close, which makes
// it return [ErrClosed]. With an empty address it listens on [DefaultAddress],
// or [DefaultSecureAddress] with [WithTLS].
// An address without a host, such as ":48898", means every interface.
func (h *host) ListenAndServe(address string) error {
	if address == "" {
		address = DefaultAddress
		if h.tls != nil {
			address = DefaultSecureAddress
		}
	}
	ln, err := new(net.ListenConfig).Listen(h.ctx, "tcp", address)
	if err != nil {
		if h.ctx.Err() != nil {
			return ErrClosed
		}
		return fmt.Errorf("ads: listen: %w", err)
	}
	return h.Serve(ln)
}

// Serve accepts connections on ln until Close, or until ln fails for good. It
// closes ln.
func (h *host) Serve(ln net.Listener) error { return h.serve(ln, false) }

func (h *host) serve(ln net.Listener, local bool) error {
	defer func() { _ = ln.Close() }()
	h.mu.Lock()
	if h.closed || h.joined {
		defer h.mu.Unlock()
		if h.joined {
			return errJoined
		}
		return ErrClosed
	}
	h.listeners[&ln] = struct{}{} // by its address: a listener need not be comparable
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.listeners, &ln)
	}()
	var delay time.Duration
	for {
		c, err := ln.Accept()
		if h.ctx.Err() != nil {
			if err == nil {
				_ = c.Close()
			}
			return ErrClosed
		}
		if err == nil {
			delay = 0
			h.accept(c, local)
			continue
		}
		if errors.Is(err, net.ErrClosed) {
			return fmt.Errorf("ads: accept: %w", err)
		}
		delay = min(max(2*delay, 5*time.Millisecond), time.Second)
		select {
		case <-time.After(delay):
		case <-h.ctx.Done():
			return ErrClosed
		}
	}
}

func (h *host) accept(nc net.Conn, local bool) {
	remote := remoteAddr(nc)
	var source ams.Addr
	peer, isPeer := nc.(PeerConn)
	if isPeer {
		remote, source.NetID = netip.AddrPort{}, peer.PeerNetID()
	}
	refuse := func(id uint64, reason string) {
		// First the event: the server can end as soon as the other side sees the refusal.
		h.stats.refused.Add(1)
		h.event(Event{Kind: ConnectionRefused, ConnID: id, Remote: remote, Source: source, Reason: reason})
		_ = nc.Close()
	}
	h.mu.Lock()
	h.nextConn++
	id := h.nextConn
	switch {
	case h.closed:
		h.mu.Unlock()
		refuse(id, "server closed")
		return
	case len(h.links)+h.shaking >= h.cfg.limits.Connections:
		h.mu.Unlock()
		refuse(id, "connection limit")
		return
	case local:
		t := transport.NewTCP(nc, h.cfg.limits.frame(), h.cfg.ioTimeout)
		h.linkLocked(id, remote, t, nil, false, newLocal(t))
		h.mu.Unlock()
		return
	case isPeer:
		reason := ""
		switch {
		case h.tls != nil:
			reason = "not with Secure ADS"
		case !h.cfg.anyClient && !h.cfg.peers[source.NetID]:
			reason = "no permission for this peer"
		default:
			frame := h.cfg.limits.frame()
			if short, ok := nc.(interface{ MaxData() int }); ok {
				frame = min(frame, count32(short.MaxData()))
			}
			t := transport.NewTCP(nc, frame, h.cfg.ioTimeout)
			h.linkLocked(id, remote, t, &source.NetID, true, nil)
		}
		h.mu.Unlock()
		if reason != "" {
			refuse(id, reason)
		}
		return
	case !h.routeFrom(remote.Addr()):
		h.mu.Unlock()
		refuse(id, "no route for this address")
		return
	case h.tls != nil && h.shaking >= h.cfg.limits.Handshakes:
		h.mu.Unlock()
		refuse(id, "handshake limit")
		return
	case h.tls != nil:
		h.shaking++
		h.goLocked(true, func() {
			// Close ends h.ctx, and with it the handshake.
			c, about, err := h.tls.Accept(h.ctx, nc, h.cfg.ioTimeout, func(id ams.NetID, login bool) bool {
				return h.allowed(id, remote.Addr()) || login && h.learn(id, remote.Addr())
			})
			h.mu.Lock()
			defer h.mu.Unlock()
			h.shaking--
			if err == nil && h.closed {
				err = ErrClosed
				_ = nc.Close()
			}
			if err != nil {
				h.stats.refused.Add(1)
				h.event(Event{Kind: ConnectionRefused, ConnID: id, Remote: remote, Reason: err.Error()})
				return
			}
			h.linkLocked(id, remote, transport.NewBare(c, h.cfg.limits.frame(), h.cfg.ioTimeout), &about.Router, false, nil)
		})
		h.mu.Unlock()
		return
	}
	h.linkLocked(id, remote, transport.NewTCP(nc, h.cfg.limits.frame(), h.cfg.ioTimeout), nil, false, nil)
	h.mu.Unlock()
}

// linkLocked starts to answer a connection. router is who proved to be at the other
// end, with TLS or of a PeerConn. h.mu is held.
func (h *host) linkLocked(id uint64, remote netip.AddrPort, t transport.Conn, router *ams.NetID, peer bool, local *local) *link {
	l := &link{h: h, id: id, remote: remote, router: router, peer: peer, t: t, frame: t.MaxData(), out: make(chan outFrame, 32), conns: map[owner]*conn{}, local: local, queue: queue{wake: make(chan struct{}, 1)}}
	if local != nil {
		local.t.OnControl(l.control)
	}
	l.ctx, l.cancel = context.WithCancel(h.ctx)
	h.links[l] = struct{}{}
	h.stats.accepted.Add(1)
	accepted := Event{Kind: ConnectionAccepted, ConnID: id, Remote: remote}
	if peer {
		accepted.Source.NetID = *router
	}
	h.event(accepted)
	for _, fn := range []func(){l.read, l.write} {
		h.goLocked(true, fn)
	}
	return l
}

func remoteAddr(c net.Conn) netip.AddrPort {
	a, err := netip.ParseAddrPort(c.RemoteAddr().String())
	if err != nil {
		return netip.AddrPort{} // not a TCP address: no route matches it
	}
	return netip.AddrPortFrom(a.Addr().Unmap(), a.Port())
}

func (h *host) routeFrom(ip netip.Addr) bool {
	if h.cfg.anyClient || h.cfg.tls != nil && h.cfg.tls.Login != nil {
		return true
	}
	for r := range h.cfg.routes {
		if r.ip == ip {
			return true
		}
	}
	return false
}

func (h *host) allowed(id ams.NetID, ip netip.Addr) bool {
	if h.cfg.anyClient || h.cfg.routes[route{id, ip}] {
		return true
	}
	h.learnedMu.Lock()
	defer h.learnedMu.Unlock()
	return h.learned[route{id, ip}]
}

// maxLearned is how many routes can come from logins.
const maxLearned = 1024

// learn adds a route for a peer that logged in, and returns false when there are too
// many.
func (h *host) learn(id ams.NetID, ip netip.Addr) bool {
	h.learnedMu.Lock()
	defer h.learnedMu.Unlock()
	if len(h.learned) >= maxLearned {
		return false
	}
	if h.learned == nil {
		h.learned = map[route]bool{}
	}
	h.learned[route{id, ip}] = true
	h.event(Event{Kind: RouteAdded, Remote: netip.AddrPortFrom(ip, 0), Source: ams.Addr{NetID: id}})
	return true
}

// goLocked starts a goroutine; library is one that Close waits for. h.mu is
// held.
func (h *host) goLocked(library bool, fn func()) {
	h.running++
	if library {
		h.wg.Add(1)
	}
	go func() {
		if library {
			defer h.wg.Done()
		}
		defer h.goroutineEnded()
		fn()
	}()
}

func (h *host) goroutineEnded() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.running--
	if !h.closed {
		return
	}
	// The queue of events outlives everything that may report one: a handler
	// that returns after Close may have changed the device.
	if h.events != nil && !h.stopped && h.running == 1 {
		h.stopped = true
		h.events.Stop()
	}
	if h.running == 0 {
		close(h.done)
	}
}

// Close stops listening and closes every connection. It does not wait for
// handlers or the event function, so that they may call it; Done and
// Wait do. What a handler returns after Close is not sent, but still
// reported as an event.
//
// Close is safe to call more than once and from multiple goroutines.
func (h *host) Close() error {
	h.mu.Lock()
	first := !h.closed
	if first {
		h.closed = true
		h.cancel()
		for ln := range h.listeners {
			_ = (*ln).Close()
		}
		h.running++ // this call reports the end of the connections
	}
	links := slices.Collect(maps.Keys(h.links))
	h.mu.Unlock()
	for _, l := range links {
		l.close(ErrClosed)
	}
	h.wg.Wait()
	if first {
		h.goroutineEnded()
	}
	return nil
}

// Done returns a channel that is closed when the server is closed and the last
// handler and event call returned.
func (h *host) Done() <-chan struct{} { return h.done }

// Wait waits for Done or the end of ctx. A handler must not call it:
// it would wait for itself.
func (h *host) Wait(ctx context.Context) error {
	select {
	case <-h.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *host) event(e Event) {
	if h.events != nil {
		e.Time = time.Now()
		h.events.Put(e)
	}
}

func (h *host) reserve(n int64) bool {
	if h.memory.Add(n) > int64(h.cfg.limits.Memory) {
		h.memory.Add(-n)
		return false
	}
	return true
}

// Stats counts what a server or a router did since it was made.
type Stats struct {
	Accepted      uint64 `json:"accepted"`      // connections
	Refused       uint64 `json:"refused"`       // connections
	Requests      uint64 `json:"requests"`      // answered or being answered
	Malformed     uint64 `json:"malformed"`     // frames that were refused, dropped or ended a connection
	Notifications uint64 `json:"notifications"` // frames that were sent, each with one sample or more
	Delayed       uint64 `json:"delayed"`       // samples put off because the client was slow or memory was short
	Unrouted      uint64 `json:"unrouted"`      // frames of local programs, and of devices on other machines, that were dropped: with another source than theirs, or for somebody who is gone or does not read
	Compatibility uint64 `json:"compatibility"` // requests accepted because of [WithCompatibility]
	HandlersBusy  uint64 `json:"handlersBusy"`  // requests refused because every handler slot was taken
	HandlersLate  uint64 `json:"handlersLate"`  // handlers that returned after their request had ended
	EventsDropped uint64 `json:"eventsDropped"`
	Connections   int    `json:"connections"` // now
	Handlers      int    `json:"handlers"`    // running now, late ones included
	Memory        int64  `json:"memory"`      // bytes counted against [Limits].Memory now
}

type counters struct {
	accepted, refused, requests, malformed, notifications, delayed, unrouted, compatibility, busy, late atomic.Uint64
}

// Stats returns the counters. They stay readable after Close.
func (h *host) Stats() Stats {
	h.mu.Lock()
	conns := len(h.links)
	h.mu.Unlock()
	return Stats{
		Accepted: h.stats.accepted.Load(), Refused: h.stats.refused.Load(), Requests: h.stats.requests.Load(), Malformed: h.stats.malformed.Load(),
		Notifications: h.stats.notifications.Load(), Delayed: h.stats.delayed.Load(), Unrouted: h.stats.unrouted.Load(), Compatibility: h.stats.compatibility.Load(), HandlersBusy: h.stats.busy.Load(), HandlersLate: h.stats.late.Load(),
		EventsDropped: h.events.Dropped(), Connections: conns, Handlers: len(h.handlers), Memory: h.memory.Load(),
	}
}
