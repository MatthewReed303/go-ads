// SPDX-License-Identifier: MIT

package server

import (
	"container/list"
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
	"github.com/otfabric/go-ads/secure"
)

// DefaultAddress is where ListenAndServe listens without an address.
const DefaultAddress = "127.0.0.1:48898"

// DefaultSecureAddress is the same with [WithTLS].
const DefaultSecureAddress = "127.0.0.1:8016"

// guard is the mutex of a host. Every section under it, and under every other mutex of
// this package, releases the mutex with a deferred Unlock right behind the Lock (a test
// reads the source for that), so that no panic leaves one held: the goroutine that
// recovers ends its connection, which takes them again.
//
// A panic in a section under this mutex can leave what it guards half changed: the
// connections, the clients, the programs and the forwardings of all. Unlock sees it, and
// the host stops once: see fault.
type guard struct {
	sync.Mutex
	once  sync.Once
	fault func() // without the mutex, on the goroutine that panicked
}

// Unlock releases the mutex. It has to be deferred by the function that locked: only
// then does it see a panic of that function, which goes on after it.
func (g *guard) Unlock() {
	r := recover()
	g.Mutex.Unlock()
	if r != nil {
		g.once.Do(g.fault)
		panic(r)
	}
}

// fail is what Unlock does after a panic, for a panic elsewhere that leaves nothing else
// to end.
func (g *guard) fail() { g.once.Do(g.fault) }

// fault stops a host after a panic under its mutex: it accepts nothing more and ends its
// connections, as Close does, on a goroutine of its own. Nothing can say what the state
// is worth then, so nothing goes on with it.
func (h *host) fault() {
	h.stats.faults.Add(1)
	h.log(slogError, "fault in the state of the server: it closes")
	go func() { // not with goLocked: the mutex is not held, and what failed may be what that needs
		returned := false
		defer func() { h.gone("close", recover(), returned) }()
		_ = h.Close()
		returned = true
	}()
}

// ends is what a goroutine of the server works for, which ends when the server panics
// on that goroutine: a connection, or the connection to a device on another machine.
type ends interface{ failed() }

// endsWith is something that ends with a function.
type endsWith func()

func (f endsWith) failed() { f() }

// sees is what a goroutine works for whose function sees by itself when something that it
// called ended the goroutine, counts that and ends what has to end. A panic that leaves
// such a function is one of the server all the same.
type sees struct{ ends }

// gone counts and logs a function that did not return: it panicked, and r is what recover
// had, or it ended its goroutine with runtime.Goexit, which recover does not tell. So who
// calls a function of the application, or a method of a connection that the application
// gave, notes when that returned. It reports whether it did not.
func (h *host) gone(callback string, r any, returned bool) bool {
	if r == nil && returned {
		return false
	}
	h.panicked(callback)
	return true
}

// caught is deferred first on every goroutine that the server starts, and by every
// function that a timer calls: see guarded. When the function there did not return, for a
// panic or the end of the goroutine, it counts and logs that and ends what the goroutine
// worked for. With nothing to end, or when that fails too, the server closes as after a
// fault in what all connections share. So no panic of the server ends the process,
// wherever it is, and nothing waits for a goroutine that is no more.
func (h *host) caught(of ends, returned *bool) {
	r := recover()
	if s, ok := of.(sees); ok {
		if of = s.ends; r == nil {
			return
		}
	}
	if !h.gone("server", r, *returned) {
		return
	}
	defer func() {
		if recover() != nil {
			h.mu.fail()
		}
	}()
	if of == nil {
		h.mu.fail()
		return
	}
	of.failed()
}

// guarded returns fn for a goroutine of its own, or for a timer, which calls it on one:
// see caught.
func (h *host) guarded(of ends, fn func()) func() {
	return func() {
		returned := false
		defer h.caught(of, &returned)
		fn()
		returned = true
	}
}

// shut closes a connection or a listener, which can be one of the application. When its
// Close panics, that is counted as one of callback, and the caller goes on. When it ends the
// goroutine, the caller does not: so what has to follow is deferred by the caller. The
// mutex of the host is not held: Close can wait for what needs that.
func (h *host) shut(callback string, end func() error) {
	returned := false
	defer func() { h.gone(callback, recover(), returned) }()
	_ = end()
	returned = true
}

// each calls fn for all of list, also for those behind one for which it ends the goroutine.
func each[T any](list []T, fn func(T)) {
	next := 0
	defer func() {
		if next < len(list) {
			each(list[next:], fn)
		}
	}()
	for next < len(list) {
		next++
		fn(list[next-1])
	}
}

// host is the network side of a [Server] or a [Router]: the listeners, the
// connections, and what bounds them. It has the devices that answer.
type host struct {
	learnedMu sync.Mutex        // after mu, when both are held
	learned   map[route]*learnt // of peers that logged in
	learnSeq  uint64

	cfg config
	tls *handshake.Server // nil without TLS

	memory     atomic.Int64
	stopping   atomic.Bool
	stats      counters
	events     *events.Shared[Event]
	logs       *events.Queue[record]
	handlers   chan struct{} // one element for each running handler
	deciding   chan struct{} // one for each authorizer that has not returned
	shareMu    sync.Mutex
	shares     map[netip.Addr]*quota // of the places in deciding, for each source address that uses or waits for one
	methods    map[netip.Addr]int64  // memory of the handles of methods, for each source that has any
	subscribed map[netip.Addr]int64  // and that of the subscriptions

	probe   atomic.Pointer[func(where string)] // of a test: see at
	limitMu sync.Mutex
	owed    map[string]uint64 // events of a kind that were left out and not told of: see owe
	// The events of the class of connections that wait in the queue, by their source, and
	// how many were left out for sources that have none in it: see offer.
	sourceMu sync.Mutex
	sources  map[netip.Addr]*ofSource
	line     list.List              // of *waiting: the events of that class, in the order of coming
	active   int                    // sources with an event in line
	owing    []*ofSource            // sources without one that are still to be told of
	unplaced uint64                 // events of sources that the server could not know
	sizes    [sourceRoom + 1]int    // how many sources have so many events in line, from one on
	looked   uint64                 // sources that place looked at: the work of making room, for the tests
	limit    events.Limiter[string] // of the records and events that can come often
	refusal  events.Fair            // of the events of refused connections
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	wg       sync.WaitGroup // what Close waits for

	mu        guard
	closed    bool
	joined    bool          // it is of a Server in a Router
	draining  bool          // Shutdown waits for the requests that run; stopping has the same
	drained   chan struct{} // closed when the first Shutdown has closed the listeners
	running   int           // goroutines, handlers included
	observers int           // of them, those of the events and the logger
	stopped   bool          // the queues of events and records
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
	h := &host{cfg: cfg, handlers: make(chan struct{}, cfg.limits.Handlers), deciding: make(chan struct{}, cfg.limits.Handlers), shares: map[netip.Addr]*quota{}, methods: map[netip.Addr]int64{}, subscribed: map[netip.Addr]int64{}, done: make(chan struct{}), drained: make(chan struct{}), refusal: events.Fair{Window: events.Window{Most: maxRefusedEvents}},
		links: map[*link]struct{}{}, listeners: map[*net.Listener]struct{}{}, devices: map[ams.Addr]*Server{}}
	if cfg.tls != nil {
		if h.tls, err = handshake.NewServer(*cfg.tls); err != nil {
			return nil, err
		}
	}
	h.ctx, h.cancel = context.WithCancel(context.Background())
	h.mu.fault = h.fault
	h.newQueues()
	if h.tls != nil {
		h.tls.Go, h.tls.Panicked = func(fn func()) bool { return h.goApplication(sees{}, fn) }, func() { h.panicked("login") }
	}
	return h, nil
}

// ListenAndServe is [Server.ListenAndServe] and [Router.ListenAndServe].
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

// Serve is [Server.Serve] and [Router.Serve].
func (h *host) Serve(ln net.Listener) error { return h.serve(ln, false) }

// listen notes a listener, by its address: a listener need not be comparable.
func (h *host) listen(ln *net.Listener) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.joined:
		return errJoined
	case h.closed || h.draining:
		return ErrClosed
	}
	h.listeners[ln] = struct{}{}
	return nil
}

func (h *host) serve(ln net.Listener, local bool) error {
	defer func() { _ = ln.Close() }()
	if err := h.listen(&ln); err != nil {
		return err
	}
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
				h.shut("connection", c.Close)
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
	returned := false
	defer func() { // of what the connection does here
		if h.gone("connection", recover(), returned) {
			h.shut("connection", nc.Close)
		}
	}()
	remote := remoteAddr(nc)
	var source ams.Addr
	peer, isPeer := nc.(PeerConn)
	frame := h.cfg.limits.frame()
	if isPeer {
		remote, source.NetID = netip.AddrPort{}, peer.PeerNetID()
		if short, ok := nc.(interface{ MaxData() int }); ok {
			frame = min(frame, count32(short.MaxData()))
		}
	}
	id, cause, reason := h.admit(nc, local, remote, source, isPeer, frame)
	returned = true
	if cause != CauseNone {
		// First the event: the server can end as soon as the other side sees the refusal.
		h.refused(Event{ConnID: id, Remote: remote, Source: source, Cause: cause, Reason: reason})
		h.shut("connection", nc.Close)
	}
}

// admit starts to answer a connection, or its handshake. It returns the number of the
// connection, and for one that is refused why. frame is the most data that a frame on it
// can have. What the connection itself says is asked before, without the mutex.
func (h *host) admit(nc net.Conn, local bool, remote netip.AddrPort, source ams.Addr, isPeer bool, frame uint32) (id uint64, cause Cause, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nextConn++
	id = h.nextConn
	switch {
	case h.closed || h.draining:
		return id, CauseClosed, "server closed"
	case len(h.links)+h.shaking >= h.cfg.limits.Connections:
		return id, CauseConnectionLimit, "connection limit"
	case local:
		t := transport.NewTCP(nc, frame, h.cfg.ioTimeout)
		h.linkLocked(&link{id: id, remote: remote, t: t, identity: IdentityLocal, local: newLocal(t)})
		return id, CauseNone, ""
	case isPeer:
		switch {
		case h.tls != nil:
			return id, CauseNoRoute, "not with Secure ADS"
		case !h.cfg.anyClient && !h.cfg.peers[source.NetID]:
			return id, CauseNoRoute, "no permission for this peer"
		}
		t := transport.NewTCP(nc, frame, h.cfg.ioTimeout)
		h.linkLocked(&link{id: id, remote: remote, t: t, router: &source.NetID, peer: true, identity: IdentityTransport})
		return id, CauseNone, ""
	case !h.routeFrom(remote.Addr()):
		return id, CauseNoRoute, "no route for this address"
	case h.tls != nil && h.shaking >= h.cfg.limits.Handshakes:
		return id, CauseHandshakeLimit, "handshake limit"
	case h.tls != nil:
		h.shaking++
		over := new(bool) // the handshake has given its place back; h.mu guards it
		h.goLocked(true, endsWith(func() { h.unshaken(nc, over) }), func() { h.shake(id, remote, nc, over) })
		return id, CauseNone, ""
	}
	h.linkLocked(&link{id: id, remote: remote, t: transport.NewTCP(nc, frame, h.cfg.ioTimeout), identity: IdentityClaimed})
	return id, CauseNone, ""
}

// shake does the handshake of Secure ADS on a connection, and starts to answer it.
func (h *host) shake(id uint64, remote netip.AddrPort, nc net.Conn, over *bool) {
	var learned *route // what this handshake keeps in use
	told := false      // the refusal is counted and reported
	refused := func(about secure.Connection, err error) {
		cause := causeOf(err)
		if cause == CauseTransport || cause == CauseMalformed { // before a connection is one
			cause = CauseHandshake
		}
		told = true
		h.refused(Event{ConnID: id, Remote: remote, Cause: cause, Reason: err.Error(), Secure: about})
	}
	// Close ends h.ctx, and with it the handshake.
	c, about, err := h.tls.Accept(h.ctx, nc, h.cfg.ioTimeout, handshake.Asked{Refusing: refused, Allowed: func(about secure.Connection, login bool) error {
		netID := about.Router
		r := route{netID, remote.Addr()}
		if h.allowed(netID, remote.Addr()) {
			// A route from a login must not make room for another one between here
			// and the connection that keeps it.
			if learned == nil && h.hold(r) {
				learned = &r
			}
			return nil
		}
		if !login {
			return errNoRoute
		}
		if !h.learn(r, id, about) {
			return errRouteLimit
		}
		learned = &r
		return nil
	}})
	if learned != nil {
		defer h.settled(*learned) // after the connection is there, which keeps the route
	}
	h.at("handshake")
	late, err := h.shaken(id, remote, c, about, err, over)
	if err != nil {
		// A refusal that the other side was told is counted and reported before that, as
		// in accept: the other side may look as soon as it sees it. What is left failed
		// without an answer, or is for shake to close.
		if !told {
			refused(about, err)
		}
		if late {
			h.shut("connection", nc.Close)
		}
	}
}

// shaken starts to answer a connection after its handshake, unless that failed with err
// or the server closed meanwhile: late says that it did, and the connection is then
// for shake to close, after the refusal is counted.
func (h *host) shaken(id uint64, remote netip.AddrPort, c *handshake.Conn, about secure.Connection, err error, over *bool) (late bool, _ error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.shaking--
	*over = true
	if err == nil && (h.closed || h.draining) {
		return true, ErrClosed
	}
	if err != nil {
		return false, err
	}
	router := about.Router
	h.linkLocked(&link{id: id, remote: remote, t: transport.NewBare(c, h.cfg.limits.frame(), h.cfg.ioTimeout), router: &router, identity: IdentityVerified, secure: about})
	return false, nil
}

// refused counts and reports a connection that was refused. Of the events, a limited
// number passes in a second: who is refused decides how many there are. The first event
// of a source passes also when others have used that number up.
func (h *host) refused(e Event) {
	h.stats.refused.Add(1)
	h.warn(slogWarn, "connection refused", e.Cause, nil, slog.Uint64("conn", e.ConnID), slog.String("remote", e.Remote.String()))
	if h.events == nil {
		return
	}
	ok, suppressed := h.refusalPasses(e.Remote.Addr())
	if !ok {
		h.stats.refusedSuppressed.Add(1)
		return
	}
	e.Kind, e.Suppressed = ConnectionRefused, suppressed+h.owedOf("refused")
	h.offer(e, func(n uint64) { h.owe("refused", n) })
}

// refusalPasses reports whether an event of a connection that was refused may pass now, and
// how many did not.
func (h *host) refusalPasses(remote netip.Addr) (bool, uint64) {
	h.limitMu.Lock()
	defer h.limitMu.Unlock()
	return h.refusal.Allow(events.Source(remote), time.Now())
}

// goApplication runs a function of the application on a goroutine that Done waits for,
// and Close does not. It returns false when the server has closed. of is as in goLocked.
func (h *host) goApplication(of ends, fn func()) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	h.goLocked(false, of, fn)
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
	accepted := l.eventOf(ConnectionAccepted, ams.Addr{}, "")
	accepted.Secure = l.secure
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
		h.goLocked(true, l, fn)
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
//
// A route and what tells of it are one step: the RouteAdded of a new route is made here,
// with the mutex that the route is added with, and so is the RouteForgotten of the one
// that made room. The route is there from now on, whatever becomes of the connection
// that logged in, with number id and what about has: the application accepted the login.
func (h *host) learn(r route, id uint64, about secure.Connection) bool {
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
	h.event(Event{Kind: RouteAdded, ConnID: id, Remote: netip.AddrPortFrom(r.ip, 0), Source: ams.Addr{NetID: r.netID}, Identity: IdentityVerified, Secure: about})
	h.log(slogInfo, "route added", slog.Uint64("conn", id), slog.String("remote", r.ip.String()), slog.String("netid", r.netID.String()), slog.String("fingerprint", about.Fingerprint.String()))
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
	h.event(Event{Kind: RouteForgotten, Remote: netip.AddrPortFrom(oldest.ip, 0), Source: ams.Addr{NetID: oldest.netID}, Cause: CauseRouteLimit, Reason: CauseRouteLimit.String()})
	h.log(slogInfo, "route forgotten", slog.String("remote", oldest.ip.String()), slog.String("netid", oldest.netID.String()))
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
//
// Every goroutine of the server starts here, and a test reads the source for that. So each
// ends in one way when the server panics on it: see caught. of is what ends then, and
// nil when the goroutine works for nothing that can end alone.
func (h *host) goLocked(library bool, of ends, fn func()) {
	h.running++
	if library {
		h.wg.Add(1)
	}
	go func() {
		if library {
			defer h.wg.Done()
		}
		defer h.goroutineEnded()
		h.guarded(of, fn)()
	}()
}

// unshaken ends a connection whose handshake the server failed on, and gives the place
// of the handshake back when the handshake has not.
func (h *host) unshaken(nc net.Conn, over *bool) {
	defer h.shakenOff(over)
	h.shut("connection", nc.Close)
}

func (h *host) shakenOff(over *bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !*over {
		*over = true
		h.shaking--
	}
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

// Close is [Server.Close] and [Router.Close].
func (h *host) Close() error {
	first, listeners, links := h.closing()
	defer func() {
		h.wg.Wait()
		if first {
			h.goroutineEnded()
		}
	}()
	defer each(links, func(l *link) { l.close(ErrClosed) })
	each(listeners, func(ln net.Listener) { h.shut("close", ln.Close) })
	return nil
}

// closing notes that the server has closed, and reports whether this call is the first
// to say so. It returns the listeners and the connections: each caller closes them, without
// the mutex, which the end of a listener can need, and so they are closed when any call of
// Close returns. None is missed: a listener that comes from now on is refused, see listen,
// and Serve closes it.
func (h *host) closing() (first bool, listeners []net.Listener, links []*link) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.at("close")
	first = !h.closed
	if first {
		h.closed = true
		h.cancel()
		h.running++ // this call reports the end of the connections
	}
	return first, h.listenersLocked(), slices.Collect(maps.Keys(h.links))
}

func (h *host) listenersLocked() []net.Listener {
	all := make([]net.Listener, 0, len(h.listeners))
	for ln := range h.listeners {
		all = append(all, *ln)
	}
	return all
}

// drain stops to accept connections. A listener that waits for application code when
// it closes has until ctx ends for that. Only the first Shutdown closes them, and another
// one waits for it, until its own ctx ends.
func (h *host) drain(ctx context.Context) {
	first, listeners := h.draw()
	if !first {
		select {
		case <-h.drained:
		case <-h.ctx.Done(): // Close was called
		case <-ctx.Done():
		}
		return
	}
	defer close(h.drained)
	each(listeners, func(ln net.Listener) {
		h.shut("close", func() error { return transport.CloseContext(ctx, ln) })
	})
}

// draw notes that the server accepts nothing more, and reports whether this call is the
// first to say so. It returns the listeners for the caller to close, as closing does.
func (h *host) draw() (first bool, listeners []net.Listener) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.draining {
		return false, nil
	}
	h.draining = true
	h.stopping.Store(true)
	h.log(slogInfo, "shutting down")
	return true, h.listenersLocked()
}

// idleLinks returns the connections that have nothing to do, and how many others there
// are, handshakes included.
func (h *host) idleLinks() (idle []*link, left int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	left = h.shaking
	for l := range h.links {
		if h.idleLocked(l) {
			idle = append(idle, l)
		} else {
			left++
		}
	}
	return idle, left
}

// Shutdown is [Server.Shutdown] and [Router.Shutdown].
func (h *host) Shutdown(ctx context.Context) error {
	h.drain(ctx)
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for {
		idle, left := h.idleLinks()
		each(idle, func(l *link) { l.close(ErrClosed) })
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

// Done is [Server.Done] and [Router.Done].
func (h *host) Done() <-chan struct{} { return h.done }

// Wait is [Server.Wait] and [Router.Wait].
func (h *host) Wait(ctx context.Context) error {
	select {
	case <-h.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// lease is memory that a function has reserved for the frame in its hands. The function
// defers free where it reserves, so what nobody took over is given back however the
// function ends: a panic that ends the connection alone leaves nothing in the count.
// pass is for who has the frame from then on, a queue or a handler, and gives it back
// later.
type lease struct {
	h *host
	n int64
}

// held reserves n bytes, or reports that there is no room for them.
func (h *host) held(n int64) (lease, bool) {
	if !h.reserve(n) {
		return lease{h: h}, false
	}
	return lease{h, n}, true
}

func (l *lease) free() { l.h.memory.Add(-l.pass()) }

// more reserves n bytes more for the same frame, or reports that there is no room.
func (l *lease) more(n int64) bool {
	if !l.h.reserve(n) {
		return false
	}
	l.n += n
	return true
}

// pass returns what the lease has, which is of the caller now.
func (l *lease) pass() int64 {
	n := l.n
	l.n = 0
	return n
}

// at is a place where a test can make the server fail: see probe.
func (h *host) at(where string) {
	if fail := h.probe.Load(); fail != nil {
		(*fail)(where)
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
	// AuthorizerBusy counts the requests, each sum as one, that were refused because they
	// got no place for their decision: the connection had its share, or none came free in
	// time. AuthorizerWaited counts the times that a request had to wait for a place.
	AuthorizerBusy   uint64 `json:"authorizerBusy"`
	AuthorizerWaited uint64 `json:"authorizerWaited"`
	// Panics counts what did not return, for a panic or because it ended its goroutine with
	// runtime.Goexit: a function of the application, which is a handler, a method, the
	// authorizer, a login or the event function; a connection or a listener that the
	// application gave; and the server itself. Each item of a sum that panics is one.
	Panics uint64 `json:"panics"`
	// Faults counts the panics of the server itself while it changed what all connections
	// share: 0 or 1, as the server closes after the first.
	Faults          uint64 `json:"faults"`
	LimitsReached   uint64 `json:"limitsReached"`   // refusals because of a limit that have a LimitReached event; connections are in Refused
	FirstFrameLate  uint64 `json:"firstFrameLate"`  // connections ended because of [WithFirstFrameTimeout]
	RoutesForgotten uint64 `json:"routesForgotten"` // routes of logins that made room for a newer one
	RefusedUnlisted uint64 `json:"refusedUnlisted"` // refused connections without an event of their own: more than 32 in a second, and not the first of its source
	// RequestsUnlisted counts the refused requests without an event of their own: more
	// than 32 of one connection in a second.
	RequestsUnlisted uint64 `json:"requestsUnlisted"`
	// SourceEventsUnlisted counts the events about connections, programs and routes without
	// an event of their own: their source had its share of the queue, or gave a place to
	// a source with less.
	SourceEventsUnlisted uint64 `json:"sourceEventsUnlisted"`
	// What the function of [WithEvents] did not get, for each class of events: the
	// changes of clients, the refused connections, the refused requests with the limits
	// that were reached, and all others.
	EventsDropped         uint64 `json:"eventsDropped"`
	RefusedEventsDropped  uint64 `json:"refusedEventsDropped"`
	RequestEventsDropped  uint64 `json:"requestEventsDropped"`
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
	requestsSuppressed, faults, busyDecisions, waitedDecisions, sourceSuppressed, securityFull          atomic.Uint64
}

func (h *host) connections() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.links)
}

// Stats is [Server.Stats] and [Router.Stats].
func (h *host) Stats() Stats {
	conns := h.connections()
	return Stats{
		Accepted: h.stats.accepted.Load(), Refused: h.stats.refused.Load(), Requests: h.stats.requests.Load(), Malformed: h.stats.malformed.Load(),
		Notifications: h.stats.notifications.Load(), Delayed: h.stats.delayed.Load(), Unrouted: h.stats.unrouted.Load(), Compatibility: h.stats.compatibility.Load(), HandlersBusy: h.stats.busy.Load(), HandlersLate: h.stats.late.Load(),
		Unauthorized: h.stats.unauthorized.Load(), AuthorizerFailed: h.stats.failedDecisions.Load(), Panics: h.stats.panics.Load() + h.events.Panics(), LimitsReached: h.stats.limits.Load(),
		FirstFrameLate: h.stats.firstFrame.Load(), RoutesForgotten: h.stats.routesForgotten.Load(), RefusedUnlisted: h.stats.refusedSuppressed.Load(),
		RequestsUnlisted: h.stats.requestsSuppressed.Load(), Faults: h.stats.faults.Load(), SourceEventsUnlisted: h.stats.sourceSuppressed.Load(),
		AuthorizerBusy: h.stats.busyDecisions.Load(), AuthorizerWaited: h.stats.waitedDecisions.Load(), RequestEventsDropped: h.events.Dropped(classRequest),
		EventsDropped: h.events.Dropped(classChange), RefusedEventsDropped: h.events.Dropped(classRefused), SecurityEventsDropped: h.events.Dropped(classSecurity) + h.stats.securityFull.Load(), LogDropped: h.logs.Dropped(),
		Connections: conns, Handlers: len(h.handlers), Authorizers: len(h.deciding), Memory: h.memory.Load(),
	}
}
