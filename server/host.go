// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	learnedMu sync.Mutex        // after mu, when both are held
	learned   map[route]*learnt // of peers that logged in
	learnSeq  uint64

	cfg config
	tls *handshake.Server // nil without TLS

	memory   atomic.Int64
	stopping atomic.Bool
	stats    counters
	events   *events.Shared[Event]
	logs     *events.Queue[record]
	handlers chan struct{} // one element for each running handler
	deciding chan struct{} // one for each authorizer that has not returned

	limitMu sync.Mutex
	limit   events.Limiter[string] // of the records and events that can come often
	refusal events.Window          // of the events of refused connections
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	wg      sync.WaitGroup // what Close waits for

	mu        sync.Mutex
	closed    bool
	joined    bool // it is of a Server in a Router
	draining  bool // Shutdown waits for the requests that run; stopping has the same
	running   int  // goroutines, handlers included
	observers int  // of them, those of the events and the logger
	stopped   bool // the queues of events and records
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
		handlerTimeout: 3 * time.Second, ioTimeout: 10 * time.Second, minCycle: 10 * time.Millisecond, authorizerTimeout: 5 * time.Second}
	for _, o := range opts {
		o(&cfg)
	}
	var err error
	if cfg.limits, err = cfg.limits.withDefaults(); err != nil {
		return nil, err
	}
	if cfg.handlerTimeout <= 0 || cfg.ioTimeout <= 0 || cfg.minCycle <= 0 || cfg.authorizerTimeout <= 0 || cfg.firstFrame < 0 {
		return nil, errors.New("ads: a timeout or cycle is not positive")
	}
	if _, err := cfg.info.Append(nil); err != nil {
		return nil, err
	}
	h := &host{cfg: cfg, handlers: make(chan struct{}, cfg.limits.Handlers), deciding: make(chan struct{}, cfg.limits.Handlers), done: make(chan struct{}), refusal: events.Window{Most: maxRefusedEvents},
		links: map[*link]struct{}{}, listeners: map[*net.Listener]struct{}{}, devices: map[ams.Addr]*Server{}}
	if cfg.tls != nil {
		if h.tls, err = handshake.NewServer(*cfg.tls); err != nil {
			return nil, err
		}
	}
	h.ctx, h.cancel = context.WithCancel(context.Background())
	h.newQueues()
	if h.tls != nil {
		h.tls.Go, h.tls.Panicked = h.goApplication, func() { h.panicked("login") }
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
	if h.closed || h.draining || h.joined {
		defer h.mu.Unlock()
		if h.joined {
			return errJoined
		}
		return ErrClosed
	}
	h.listeners[&ln] = struct{}{} // by its address: a listener need not be comparable
	h.mu.Unlock()
	if h.logs != nil {
		h.log(slogInfo, "listening", slog.String("address", ln.Addr().String()))
	}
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
		if h.stopping.Load() { // Shutdown closed the listener
			return ErrClosed
		}
		if errors.Is(err, net.ErrClosed) {
			return fmt.Errorf("ads: accept: %w", err)
		}
		h.warn(slogError, "accept failed", CauseTransport, nil)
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
	h.mu.Lock()
	h.nextConn++
	id := h.nextConn
	refuse := func(cause Cause, reason string) {
		h.mu.Unlock()
		// First the event: the server can end as soon as the other side sees the refusal.
		h.refused(Event{ConnID: id, Remote: remote, Source: source, Cause: cause, Reason: reason})
		_ = nc.Close()
	}
	switch {
	case h.closed || h.draining:
		refuse(CauseClosed, "server closed")
		return
	case len(h.links)+h.shaking >= h.cfg.limits.Connections:
		refuse(CauseConnectionLimit, "connection limit")
		return
	case local:
		t := transport.NewTCP(nc, h.cfg.limits.frame(), h.cfg.ioTimeout)
		h.linkLocked(&link{id: id, remote: remote, t: t, identity: IdentityLocal, local: newLocal(t)})
		h.mu.Unlock()
		return
	case isPeer:
		switch {
		case h.tls != nil:
			refuse(CauseNoRoute, "not with Secure ADS")
		case !h.cfg.anyClient && !h.cfg.peers[source.NetID]:
			refuse(CauseNoRoute, "no permission for this peer")
		default:
			frame := h.cfg.limits.frame()
			if short, ok := nc.(interface{ MaxData() int }); ok {
				frame = min(frame, count32(short.MaxData()))
			}
			t := transport.NewTCP(nc, frame, h.cfg.ioTimeout)
			h.linkLocked(&link{id: id, remote: remote, t: t, router: &source.NetID, peer: true, identity: IdentityTransport})
			h.mu.Unlock()
		}
		return
	case !h.routeFrom(remote.Addr()):
		refuse(CauseNoRoute, "no route for this address")
		return
	case h.tls != nil && h.shaking >= h.cfg.limits.Handshakes:
		refuse(CauseHandshakeLimit, "handshake limit")
		return
	case h.tls != nil:
		h.shaking++
		h.goLocked(true, func() { h.shake(id, remote, nc) })
		h.mu.Unlock()
		return
	}
	h.linkLocked(&link{id: id, remote: remote, t: transport.NewTCP(nc, h.cfg.limits.frame(), h.cfg.ioTimeout), identity: IdentityClaimed})
	h.mu.Unlock()
}

// shake does the handshake of Secure ADS on a connection, and starts to answer it.
func (h *host) shake(id uint64, remote netip.AddrPort, nc net.Conn) {
	var learned *route // what this handshake keeps in use
	known := false     // it was there before
	// Close ends h.ctx, and with it the handshake.
	c, about, err := h.tls.Accept(h.ctx, nc, h.cfg.ioTimeout, func(netID ams.NetID, login bool) error {
		r := route{netID, remote.Addr()}
		if h.allowed(netID, remote.Addr()) {
			// A route from a login must not make room for another one between here
			// and the connection that keeps it.
			if learned == nil && h.hold(r) {
				learned, known = &r, true
			}
			return nil
		}
		if !login {
			return errNoRoute
		}
		if !h.learn(r) {
			return errRouteLimit
		}
		learned = &r
		return nil
	})
	h.mu.Lock()
	h.shaking--
	if err == nil && (h.closed || h.draining) {
		err = ErrClosed
		_ = nc.Close()
	}
	if learned != nil {
		defer h.settled(*learned) // after the connection is there, which keeps the route
	}
	if err != nil {
		h.mu.Unlock()
		cause := causeOf(err)
		if cause == CauseTransport || cause == CauseMalformed { // before a connection is one
			cause = CauseHandshake
		}
		h.refused(Event{ConnID: id, Remote: remote, Cause: cause, Reason: err.Error(), Secure: about})
		return
	}
	defer h.mu.Unlock()
	if learned != nil && !known {
		h.event(Event{Kind: RouteAdded, ConnID: id, Remote: netip.AddrPortFrom(remote.Addr(), 0), Source: ams.Addr{NetID: learned.netID}, Identity: IdentityVerified, Secure: about})
		h.log(slogInfo, "route added", slog.Uint64("conn", id), slog.String("remote", remote.Addr().String()), slog.String("netid", learned.netID.String()), slog.String("fingerprint", about.Fingerprint.String()))
	}
	router := about.Router
	h.linkLocked(&link{id: id, remote: remote, t: transport.NewBare(c, h.cfg.limits.frame(), h.cfg.ioTimeout), router: &router, identity: IdentityVerified, secure: about})
}

// refused counts and reports a connection that was refused. Of the events, a limited
// number passes in a second: who is refused decides how many there are.
func (h *host) refused(e Event) {
	h.stats.refused.Add(1)
	h.warn(slogWarn, "connection refused", e.Cause, nil, slog.Uint64("conn", e.ConnID), slog.String("remote", e.Remote.String()))
	if h.events == nil {
		return
	}
	h.limitMu.Lock()
	ok, suppressed := h.refusal.Allow(time.Now())
	h.limitMu.Unlock()
	if !ok {
		h.stats.refusedSuppressed.Add(1)
		return
	}
	e.Kind, e.Suppressed = ConnectionRefused, suppressed
	h.event(e)
}

// goApplication runs a function of the application on a goroutine that Done waits for,
// and Close does not. It returns false when the server has closed.
func (h *host) goApplication(fn func()) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	h.goLocked(false, fn)
	return true
}

// linkLocked starts to answer a connection. l.router is who proved to be at the other
// end, with TLS or of a PeerConn. h.mu is held.
func (h *host) linkLocked(l *link) *link {
	l.h, l.frame, l.out, l.conns, l.queue = h, l.t.MaxData(), make(chan outFrame, 32), map[owner]*conn{}, queue{wake: make(chan struct{}, 1)}
	if l.local != nil {
		l.local.t.OnControl(l.control)
	}
	l.ctx, l.cancel = context.WithCancel(h.ctx)
	h.links[l] = struct{}{}
	h.stats.accepted.Add(1)
	accepted := Event{Kind: ConnectionAccepted, ConnID: l.id, Remote: l.remote, Identity: l.identity, Secure: l.secure}
	attrs := []slog.Attr{slog.Uint64("conn", l.id), slog.String("remote", l.remote.String()), slog.String("identity", l.identity.String())}
	if l.router != nil {
		accepted.Source.NetID = *l.router
		attrs = append(attrs, slog.String("netid", l.router.String()))
	}
	if l.identity == IdentityVerified {
		attrs = append(attrs, slog.String("fingerprint", l.secure.Fingerprint.String()))
	}
	h.event(accepted)
	h.log(slogInfo, "connection accepted", attrs...)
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
	e := h.learned[route{id, ip}]
	if e == nil {
		return false
	}
	h.learnSeq++
	e.used = h.learnSeq
	return true
}

// maxLearned is how many routes can come from logins.
const maxLearned = 1024

// learnt is a route that a login added.
type learnt struct {
	used    uint64 // when a request or a login last used it, as a number that grows
	pending int    // handshakes that got it and have no connection yet
}

// learn adds a route for a peer that logged in. When there are as many as can be, it
// takes the place of the one that was used longest ago and has no connection; it returns
// false when all of them have one. The route counts as in use until settled is called
// for it.
func (h *host) learn(r route) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.learnedMu.Lock()
	defer h.learnedMu.Unlock()
	h.learnSeq++
	if e := h.learned[r]; e != nil {
		e.used = h.learnSeq
		e.pending++
		return true
	}
	if len(h.learned) >= maxLearned && !h.forgetLearnedLocked() {
		h.limitReached(CauseRouteLimit, nil)
		return false
	}
	if h.learned == nil {
		h.learned = map[route]*learnt{}
	}
	h.learned[r] = &learnt{used: h.learnSeq, pending: 1}
	return true
}

// forgetLearnedLocked takes out the learned route that was used longest ago, of those
// without a connection. Both mutexes are held.
func (h *host) forgetLearnedLocked() bool {
	live := map[route]bool{}
	for l := range h.links {
		if l.identity == IdentityVerified {
			live[route{*l.router, l.remote.Addr()}] = true
		}
	}
	var oldest *route
	for r, e := range h.learned {
		if e.pending == 0 && !live[r] && (oldest == nil || e.used < h.learned[*oldest].used) {
			oldest = &r
		}
	}
	if oldest == nil {
		return false
	}
	delete(h.learned, *oldest)
	h.stats.routesForgotten.Add(1)
	for r := range h.learned {
		if r.netID == oldest.netID {
			return true // another address still has this NetID
		}
	}
	if h.tls != nil {
		h.tls.Forget(oldest.netID)
	}
	return true
}

// settled ends what learn began: the handshake has a connection now, or has failed. The
// route stays in both cases, since the application accepted the login.
// hold keeps a route from a login in use until settled is called for it, and reports
// whether r is one.
func (h *host) hold(r route) bool {
	h.learnedMu.Lock()
	defer h.learnedMu.Unlock()
	e := h.learned[r]
	if e != nil {
		e.pending++
	}
	return e != nil
}

func (h *host) settled(r route) {
	h.learnedMu.Lock()
	defer h.learnedMu.Unlock()
	if e := h.learned[r]; e != nil && e.pending > 0 {
		e.pending--
	}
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
	// The queues of events and records outlive everything that may report one: a
	// handler that returns after Close may have changed the device.
	if h.observers > 0 && !h.stopped && h.running == h.observers {
		h.stopped = true
		h.log(slogInfo, "closed")
		h.events.Stop()
		if h.logs != nil {
			h.logs.Stop()
		}
	}
	if h.running == 0 {
		close(h.done)
	}
}

// Close stops listening and closes every connection at once. It does not wait for
// handlers, the authorizer, the event function or the logger, so that they may call it;
// Done and Wait do. What a handler returns after Close is not sent, but still
// reported as an event. Shutdown is the orderly end.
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

// Shutdown ends the server in order: it stops listening and takes no new connection, lets
// the requests that have begun get their answers, and then closes each connection and
// does what Close does. A request that comes while it waits is answered with
// [adscodec.CodeTargetPortNotFound] and not carried out. Subscriptions end with their
// connection, without a last sample.
//
// A request has begun when the server has read its header. It is over when its answer was
// written to the connection, or dropped; one that a router passed on, when the answer of
// the device or the program came back. Shutdown waits for that until ctx ends, and for
// nothing else: not for a handler that goes on after its request got the answer that it
// took too long, and not for the event function or the logger, which Wait is for. When
// ctx ends first, it closes what is left as Close does and returns the error of ctx; the
// requests that ran then get no answer.
//
// Shutdown is safe to call more than once and from multiple goroutines, and together
// with Close, which wins. A handler must not call it: it would wait for itself.
func (h *host) Shutdown(ctx context.Context) error {
	h.mu.Lock()
	if !h.closed && !h.draining {
		h.draining = true
		h.stopping.Store(true)
		for ln := range h.listeners {
			_ = (*ln).Close()
		}
		h.log(slogInfo, "shutting down")
	}
	h.mu.Unlock()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for {
		h.mu.Lock()
		var idle []*link
		left := h.shaking
		for l := range h.links {
			if h.idleLocked(l) {
				idle = append(idle, l)
			} else {
				left++
			}
		}
		h.mu.Unlock()
		for _, l := range idle {
			l.close(ErrClosed)
		}
		if left == 0 {
			return h.Close()
		}
		select {
		case <-tick.C:
		case <-h.ctx.Done(): // Close was called
			return h.Close()
		case <-ctx.Done():
			_ = h.Close()
			return ctx.Err()
		}
	}
}

// idleLocked reports whether a connection has no request that has begun and is not over.
// That of a program on this machine is idle when nobody waits for the program, and
// stays until the connections of the clients are gone: they may still get an answer that
// refers to it.
func (h *host) idleLocked(l *link) bool {
	if l.reading.Load() || l.inflight.Load() > 0 || l.unsent.Load() > 0 {
		return false
	}
	for _, f := range h.forwards {
		for _, g := range f.guests {
			if g.link == l && g.waiting > 0 {
				return false
			}
		}
	}
	if h.ports != nil {
		for _, p := range h.ports.programs {
			if p.load[l] > 0 || p.link == l && len(p.waiting) > 0 {
				return false
			}
		}
	}
	if l.local != nil {
		for other := range h.links {
			if other.local == nil {
				return false
			}
		}
	}
	return true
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
		h.events.Put(e.Kind.class(), e)
	}
}

func (h *host) reserve(n int64) bool {
	if h.memory.Add(n) > int64(h.cfg.limits.Memory) {
		h.memory.Add(-n)
		h.limitReached(CauseMemoryLimit, nil)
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
	// Unauthorized counts the requests that were refused because of the [Authorizer]:
	// by its decision, or because it failed. AuthorizerFailed counts the second kind
	// alone: a panic, the end of its goroutine, a decision that came too late, or none
	// that was free.
	Unauthorized     uint64 `json:"unauthorized"`
	AuthorizerFailed uint64 `json:"authorizerFailed"`
	Panics           uint64 `json:"panics"`          // functions of the application that panicked: a handler, the authorizer, a login, the event function
	LimitsReached    uint64 `json:"limitsReached"`   // refusals because of a limit that have a LimitReached event; connections are in Refused
	FirstFrameLate   uint64 `json:"firstFrameLate"`  // connections ended because of [WithFirstFrameTimeout]
	RoutesForgotten  uint64 `json:"routesForgotten"` // routes of logins that made room for a newer one
	RefusedUnlisted  uint64 `json:"refusedUnlisted"` // refused connections without an event of their own: more than 32 in a second
	// What the function of [WithEvents] did not get, for each class of events: the
	// changes of clients, the refused connections, and all others.
	EventsDropped         uint64 `json:"eventsDropped"`
	RefusedEventsDropped  uint64 `json:"refusedEventsDropped"`
	SecurityEventsDropped uint64 `json:"securityEventsDropped"`
	LogDropped            uint64 `json:"logDropped"`  // records lost because the logger of [WithLogger] was slow or panicked
	Connections           int    `json:"connections"` // now
	Handlers              int    `json:"handlers"`    // running now, late ones included
	Authorizers           int    `json:"authorizers"` // running now, late ones included
	Memory                int64  `json:"memory"`      // bytes counted against [Limits].Memory now
}

type counters struct {
	accepted, refused, requests, malformed, notifications, delayed, unrouted, compatibility, busy, late atomic.Uint64
	unauthorized, failedDecisions, panics, limits, firstFrame, routesForgotten, refusedSuppressed       atomic.Uint64
}

// Stats returns the counters. They stay readable after Close.
func (h *host) Stats() Stats {
	h.mu.Lock()
	conns := len(h.links)
	h.mu.Unlock()
	return Stats{
		Accepted: h.stats.accepted.Load(), Refused: h.stats.refused.Load(), Requests: h.stats.requests.Load(), Malformed: h.stats.malformed.Load(),
		Notifications: h.stats.notifications.Load(), Delayed: h.stats.delayed.Load(), Unrouted: h.stats.unrouted.Load(), Compatibility: h.stats.compatibility.Load(), HandlersBusy: h.stats.busy.Load(), HandlersLate: h.stats.late.Load(),
		Unauthorized: h.stats.unauthorized.Load(), AuthorizerFailed: h.stats.failedDecisions.Load(), Panics: h.stats.panics.Load() + h.events.Panics(), LimitsReached: h.stats.limits.Load(),
		FirstFrameLate: h.stats.firstFrame.Load(), RoutesForgotten: h.stats.routesForgotten.Load(), RefusedUnlisted: h.stats.refusedSuppressed.Load(),
		EventsDropped: h.events.Dropped(classChange), RefusedEventsDropped: h.events.Dropped(classRefused), SecurityEventsDropped: h.events.Dropped(classSecurity), LogDropped: h.logs.Dropped(),
		Connections: conns, Handlers: len(h.handlers), Authorizers: len(h.deciding), Memory: h.memory.Load(),
	}
}
