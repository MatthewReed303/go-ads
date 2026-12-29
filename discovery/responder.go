// SPDX-License-Identifier: MIT

package discovery

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/events"
)

// DefaultAddress is where a [Responder] listens unless it gets an address.
const DefaultAddress = "127.0.0.1:" + DefaultPort

// Info is what a [Responder] says about its device.
type Info struct {
	NetID   ams.NetID
	Name    string // of the computer, ASCII
	Version Version

	// These are not in the answer when they are empty.
	FQDN        string // full host name, ASCII
	Description string // ASCII
	// Fingerprint is that of the certificate for Secure ADS: the SHA-256 in hex, without
	// colons, as package secure prints it. It is a hint for people and not a proof: anybody
	// can answer a datagram.
	Fingerprint string
}

// RouteRequest is what a [RouteHandler] gets. Nothing in it is proven, and the
// password arrived in clear.
type RouteRequest struct {
	Route
	Remote netip.AddrPort
}

// RouteHandler decides about a route request. The request is answered with
// success when it returns nil, with an [adscodec.ReturnCode] that its error
// wraps, and with [adscodec.CodeDeviceError] for any other error or a panic. A
// wrong password is [adscodec.CodeInvalidAccess].
//
// The responder calls it for one request at a time, on a goroutine of its own,
// and answers nothing meanwhile. ctx ends with Close, and after the time of
// [WithHandlerTimeout]: the request is then answered with
// [adscodec.CodeDeviceError], also when the handler returns nil later, so a handler
// that adds a route has to look at ctx before it does. Until a handler that was
// given up returns, every route request is refused with [adscodec.CodeBusy]
// without a call. A handler that panics or ends its goroutine refuses.
type RouteHandler func(ctx context.Context, r RouteRequest) error

// ResponderOption configures a [Responder].
type ResponderOption func(*Responder)

// WithLogger sets where a responder logs: that it listens and ends, route requests
// with their result, and a handler that panics, is late or is busy. The default is
// to log nothing. OBSERVABILITY.md lists the records. None has a user, a password or
// a text that a peer chose. A record that comes often comes once a second.
func WithLogger(l *slog.Logger) ResponderOption {
	return func(r *Responder) { r.logger = l }
}

// WithHandlerTimeout sets how long a [RouteHandler] has. The default is 5 seconds.
func WithHandlerTimeout(d time.Duration) ResponderOption {
	return func(r *Responder) { r.timeout = d }
}

// ResponderStats counts what a [Responder] did. The names have no label, and none
// comes from a peer.
type ResponderStats struct {
	Requests      uint64 `json:"requests"`      // datagrams that were valid requests
	Ignored       uint64 `json:"ignored"`       // datagrams that were not
	Answers       uint64 `json:"answers"`       // sent
	RouteRequests uint64 `json:"routeRequests"` // of the requests
	RoutesRefused uint64 `json:"routesRefused"` // of those, by the handler or for one of the reasons below
	HandlerBusy   uint64 `json:"handlerBusy"`   // refused because a handler that was given up still ran
	HandlerLate   uint64 `json:"handlerLate"`   // refused because the handler did not return in time
	Panics        uint64 `json:"panics"`        // of the handler
	LogDropped    uint64 `json:"logDropped"`    // records lost because the logger was slow
}

type responderStats struct {
	requests, ignored, answers, routes, refused, busy, late, panics atomic.Uint64
}

// record is what waits for the logger.
type record struct {
	level slog.Level
	msg   string
	attrs []slog.Attr
}

// Responder answers [Identify], [Search] and [AddRoute] for a device. Without
// a [RouteHandler] it refuses every route request.
//
// It adds no route itself: package server takes its routes when it is made.
type Responder struct {
	answer  []adscodec.ServiceTag
	source  ams.Addr
	handler RouteHandler
	ctx     context.Context
	cancel  context.CancelFunc

	logger  *slog.Logger
	logs    *events.Queue[record]
	timeout time.Duration
	slot    chan struct{} // taken while a handler runs
	stats   responderStats
	serving sync.WaitGroup

	mu       sync.Mutex
	closed   bool
	stopping bool // Shutdown: nothing new is read
	conns    map[net.PacketConn]struct{}
	limit    events.Limiter[string]
	now      func() time.Time // for the log; a test has its own
}

// NewResponder returns a responder for a device. h may be nil.
func NewResponder(i Info, h RouteHandler, opts ...ResponderOption) (*Responder, error) {
	name, err := adscodec.TextTag(adscodec.TagHost, i.Name)
	if err != nil {
		return nil, fmt.Errorf("ads: device name: %w", err)
	}
	if i.NetID == (ams.NetID{}) || len(i.Name) > 255 {
		return nil, fmt.Errorf("ads: %w: no NetID, or a name longer than 255 bytes", adscodec.ErrValue)
	}
	r := &Responder{now: time.Now, source: ams.Addr{NetID: i.NetID, Port: adscodec.PortSystemService}, handler: h, conns: map[net.PacketConn]struct{}{}, timeout: 5 * time.Second, slot: make(chan struct{}, 1)}
	for _, o := range opts {
		o(r)
	}
	if r.timeout <= 0 {
		return nil, fmt.Errorf("ads: %w: a handler timeout of %v", adscodec.ErrValue, r.timeout)
	}
	if l := r.logger; l != nil {
		r.logs = events.New(64, func(e record) { l.LogAttrs(context.Background(), e.level, e.msg, e.attrs...) }, func() {})
	}
	r.answer = []adscodec.ServiceTag{name, {ID: adscodec.TagVersion, Data: binary.LittleEndian.AppendUint16([]byte{i.Version.Major, i.Version.Minor}, i.Version.Build)}}
	for _, v := range []struct {
		id   adscodec.TagID
		text string
	}{{adscodec.TagFQDN, i.FQDN}, {adscodec.TagDescription, i.Description}, {adscodec.TagFingerprint, i.Fingerprint}} {
		if v.text == "" {
			continue
		}
		t, err := adscodec.TextTag(v.id, v.text)
		if err != nil || len(v.text) > 255 {
			return nil, fmt.Errorf("ads: %w: tag %d: %q is not ASCII, or longer than 255 bytes", adscodec.ErrValue, v.id, v.text)
		}
		r.answer = append(r.answer, t)
	}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	return r, nil
}

// ListenAndServe listens on a UDP address and answers until Close, which makes
// it return [ErrClosed]. With an empty address it listens on [DefaultAddress].
// To get broadcasts, a device usually has to listen on every interface, with
// ":48899".
func (r *Responder) ListenAndServe(address string) error {
	if address == "" {
		address = DefaultAddress
	}
	conn, err := new(net.ListenConfig).ListenPacket(r.ctx, "udp4", address)
	if err != nil {
		if r.ctx.Err() != nil {
			return ErrClosed
		}
		return fmt.Errorf("ads: listen: %w", err)
	}
	return r.Serve(conn)
}

// Serve answers on conn until Close or Shutdown, or until conn is closed. It closes
// conn. Datagrams that are not valid requests are ignored.
func (r *Responder) Serve(conn net.PacketConn) error {
	defer func() { _ = conn.Close() }()
	if !r.begin(conn) {
		return ErrClosed
	}
	defer r.serving.Done()
	defer r.forget(conn)
	r.log(slog.LevelInfo, "listening", slog.String("address", conn.LocalAddr().String()))
	buf := make([]byte, maxDatagram)
	for {
		n, from, err := conn.ReadFrom(buf)
		if r.ended() {
			return ErrClosed
		}
		if errors.Is(err, net.ErrClosed) {
			return fmt.Errorf("ads: read: %w", err)
		}
		if err != nil {
			time.Sleep(5 * time.Millisecond) // see Search
			continue
		}
		if b := r.respond(buf[:n], from); b != nil && r.ctx.Err() == nil {
			r.stats.answers.Add(1)
			_, _ = conn.WriteTo(b, from) // the requester asks again
		}
	}
}

// begin notes a connection that Serve answers on, unless Close or Shutdown was called.
// The mutex is released by a deferred call, here and everywhere: a panic of a
// connection or a handler of the application leaves it free.
func (r *Responder) begin(conn net.PacketConn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.stopping {
		return false
	}
	r.conns[conn] = struct{}{}
	r.serving.Add(1)
	return true
}

func (r *Responder) forget(conn net.PacketConn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.conns, conn)
}

// ended reports whether Close or Shutdown was called.
func (r *Responder) ended() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed || r.stopping
}

// Close stops every Serve at once. It does not wait for a running handler, whose
// request stays without an answer. It is safe to call more than once and from
// multiple goroutines, also together with Shutdown.
func (r *Responder) Close() error {
	if r.closeConns() {
		r.log(slog.LevelInfo, "closed")
		r.logs.Stop()
	}
	return nil
}

// closeConns closes what Serve reads from, and reports whether this was the first time.
func (r *Responder) closeConns() (first bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	first = !r.closed
	r.closed = true
	r.cancel()
	for c := range r.conns {
		_ = c.Close()
	}
	return first
}

// stop makes every Serve return when it has answered what it has.
func (r *Responder) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopping = true
	for c := range r.conns {
		_ = c.SetReadDeadline(time.Now()) // wakes the Serve that waits for a datagram
	}
}

// Shutdown ends the responder in order: it reads no new datagram, lets the request
// that is being answered get its answer, and then does what Close does. A route
// request whose handler runs is answered when the handler returns, or after the time
// of [WithHandlerTimeout]. When ctx ends first, Shutdown closes at once and returns
// the error of ctx; that request then has no answer. It does not wait then for a Serve
// to return: one whose connection does not end a read or a write when it is closed
// returns when the connection lets it.
//
// It is safe to call more than once and from multiple goroutines, and together with
// Close, which wins. A handler must not call it: it would wait for itself.
func (r *Responder) Shutdown(ctx context.Context) error {
	r.stop()
	done := make(chan struct{})
	go func() { r.serving.Wait(); close(done) }()
	var err error
	select {
	case <-done:
	case <-ctx.Done():
		err = ctx.Err()
	}
	_ = r.Close()
	return err
}

// Stats returns the counters.
func (r *Responder) Stats() ResponderStats {
	s := &r.stats
	return ResponderStats{Requests: s.requests.Load(), Ignored: s.ignored.Load(), Answers: s.answers.Load(), RouteRequests: s.routes.Load(), RoutesRefused: s.refused.Load(),
		HandlerBusy: s.busy.Load(), HandlerLate: s.late.Load(), Panics: s.panics.Load(), LogDropped: r.logs.Dropped()}
}

// allow reports whether a record of a kind may pass now, and how many did not.
func (r *Responder) allow(kind string) (bool, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.limit.Allow(kind, r.now())
}

func (r *Responder) log(level slog.Level, msg string, attrs ...slog.Attr) {
	if r.logs != nil {
		r.logs.Put(record{level, "ads discovery: " + msg, attrs})
	}
}

// often logs something that a peer can cause: once a second for each message and
// kind, with the number of those that were left out.
func (r *Responder) often(level slog.Level, msg, kind string, attrs ...slog.Attr) {
	if r.logs == nil {
		return
	}
	ok, suppressed := r.allow(msg + kind)
	if !ok {
		return
	}
	if suppressed > 0 {
		attrs = append(attrs, slog.Uint64("suppressed", suppressed))
	}
	r.log(level, msg, attrs...)
}

// respond returns the answer to a datagram, or nil for none.
func (r *Responder) respond(b []byte, from net.Addr) []byte {
	m, err := adscodec.ParseServiceMessage(b)
	if err != nil {
		r.stats.ignored.Add(1)
		return nil
	}
	a := adscodec.ServiceMessage{InvokeID: m.InvokeID, Service: m.Service | adscodec.ServiceAnswer, Source: r.source}
	switch m.Service {
	case adscodec.ServiceIdentify:
		r.stats.requests.Add(1)
		a.Tags = r.answer
	case adscodec.ServiceAddRoute:
		r.stats.requests.Add(1)
		r.stats.routes.Add(1)
		code := r.route(m, from)
		if code != adscodec.CodeOK {
			r.stats.refused.Add(1)
		}
		a.Tags = []adscodec.ServiceTag{{ID: adscodec.TagStatus, Data: binary.LittleEndian.AppendUint32(nil, uint32(code))}}
	default:
		r.stats.ignored.Add(1)
		return nil
	}
	out, err := a.Append(nil)
	if err != nil {
		return nil
	}
	return out
}

func (r *Responder) route(m adscodec.ServiceMessage, from net.Addr) adscodec.ReturnCode {
	if r.handler == nil {
		return adscodec.CodeServiceNotSupported
	}
	route, err := routeFrom(m)
	if err != nil {
		return adscodec.CodeInvalidData
	}
	var remote netip.AddrPort
	if a, err := netip.ParseAddrPort(from.String()); err == nil {
		remote = netip.AddrPortFrom(a.Addr().Unmap(), a.Port())
	}
	who := []slog.Attr{slog.String("remote", remote.String()), slog.String("netid", route.NetID.String())}
	select {
	case r.slot <- struct{}{}:
	default: // one that was given up still runs
		r.stats.busy.Add(1)
		r.often(slog.LevelWarn, "route handler failed", "busy", append(who, slog.String("cause", "busy"))...)
		return adscodec.CodeBusy
	}
	ctx, cancel := context.WithTimeout(r.ctx, r.timeout)
	defer cancel()
	result := make(chan adscodec.ReturnCode, 1)
	go func() {
		code := adscodec.CodeDeviceError // unless the handler returns
		defer func() {
			if recover() != nil {
				r.stats.panics.Add(1)
				r.log(slog.LevelError, "callback panicked", slog.String("callback", "route handler"))
			}
			<-r.slot
			result <- code // has room: nobody may wait for it any more
		}()
		code = codeOf(r.handler(ctx, RouteRequest{route, remote}))
	}()
	select {
	case code := <-result:
		if ctx.Err() == nil {
			level, text := slog.LevelInfo, "added"
			if code != adscodec.CodeOK {
				level, text = slog.LevelWarn, "refused"
			}
			r.often(level, "route request", text, append(who, slog.String("result", text))...)
			return code
		}
	case <-ctx.Done():
	}
	if r.ctx.Err() == nil { // not the end of the responder: the handler took too long
		r.stats.late.Add(1)
		r.often(slog.LevelWarn, "route handler failed", "late", append(who, slog.String("cause", "late"))...)
	}
	return adscodec.CodeDeviceError
}

// codeOf returns what a handler answers with its error.
func codeOf(err error) adscodec.ReturnCode {
	if err == nil {
		return adscodec.CodeOK
	}
	if code, ok := errors.AsType[adscodec.ReturnCode](err); ok && code != adscodec.CodeOK {
		return code
	}
	return adscodec.CodeDeviceError
}
