// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// Reconnect says how a [Session] waits before it tries again: MinWait after the
// first failure and twice as long after each further one, up to MaxWait. Each wait
// is shortened by a random part, at most half of it, so that many clients of one
// device do not come back at the same time.
//
// The waits start again at MinWait after a connection on which the device gave a
// valid answer. A TCP connection alone does not count: a router without a route
// for the client accepts it, and closes it later.
type Reconnect struct {
	MinWait time.Duration // 1 s when 0
	MaxWait time.Duration // 30 s when 0
}

// backoff is the state of the waits.
type backoff struct {
	Reconnect
	next time.Duration
}

// wait returns the next wait and doubles the one after it.
func (b *backoff) wait() time.Duration {
	d := max(b.next, b.MinWait)
	b.next = min(2*d, b.MaxWait)
	return d - rand.N(d/2+1)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Session keeps a connection to one AMS router. When the connection is lost it
// makes another [Client], never two at a time, until Close.
//
// It repeats nothing. A request in flight when the connection is lost fails with
// [ErrOutcomeUnknown], a write as well as a read, and what a [Client] gave out,
// such as a [Handle] or [Types], ends with that Client. Only the subscriptions of
// [Session.Subscribe] come back.
//
// A connection on which nothing was answered is given up when the time of
// [WithRequestTimeout] has passed since the first request on it was sent: some
// routers accept a new connection and leave it without answers. The request is not
// sent again.
//
// A connection that breaks without a word later, such as a cable that is pulled, is
// noticed by the next request that times out in TCP, or by the keep-alive of the
// operating system, which takes minutes. [Session.WatchRestarts] notices it sooner.
type Session struct {
	address string
	opts    []Option
	wait    Reconnect
	ctx     context.Context
	cancel  context.CancelFunc
	ended   chan struct{} // the connections
	done    chan struct{}

	mu      sync.Mutex
	client  *Client               // nil while there is none
	err     error                 // why there is none
	changed chan struct{}         // closed when client changes
	ending  bool                  // Close or Shutdown was called
	running int                   // goroutines
	stats   SessionStats          // Total has the records that the clients that ended did not log, and no more
	total   *counters             // what all clients counted, each as it counted it for itself
	starts  map[ams.NetID]*starts // of the devices that were looked at
	watched []ams.NetID           // by [Session.WatchRestarts]
	clients []*Client             // those that did not end yet: a handler can outlive its connection
}

// SessionStats counts what a session did.
type SessionStats struct {
	Connections    uint64 `json:"connections"`    // made, the first included
	FailedAttempts uint64 `json:"failedAttempts"` // to connect again
	Subscriptions  int    `json:"subscriptions"`  // of [Session.Subscribe], now
	// Unfinished is how many connections before this one have not ended: a handler of
	// theirs still runs. With [MaxUnfinished] of them the session does not connect again.
	Unfinished int `json:"unfinished"`

	// Total has what every connection of the session counted in its [Stats], also those
	// that were short, and also what one counts after it has ended: a request that
	// was on its way then, and one that is asked of it later. Each is counted once, when
	// its connection counts it. Pending, Subscriptions, Handles and Memory are what is
	// in use now.
	Total Stats `json:"total"`
}

// MaxUnfinished is how many connections that were lost can wait for their handlers at a
// time. A handler that does not return keeps its [Client], with what that one holds. A
// session with that many does not connect again until one of them has ended:
// [Session.Client] fails with [ErrConnectionLost] and says so.
const MaxUnfinished = 4

// DialSession connects as [Dial] does. When that fails it returns the error and
// tries nothing again. ctx limits this first connection only; each later attempt
// has the request timeout. The options hold for every connection.
func DialSession(ctx context.Context, address string, r Reconnect, opts ...Option) (*Session, error) {
	if r.MinWait == 0 {
		r.MinWait = time.Second
	}
	if r.MaxWait == 0 {
		r.MaxWait = max(30*time.Second, r.MinWait)
	}
	if r.MinWait < 0 || r.MaxWait < r.MinWait {
		return nil, fmt.Errorf("ads: reconnect: waits from %v to %v", r.MinWait, r.MaxWait)
	}
	// Every client of the session counts into total what it counts for itself, at the
	// time and for as long as it does: also after its connection has ended.
	total := new(counters)
	opts = append(slices.Clone(opts), func(c *config) { c.total = total })
	c, err := Dial(ctx, address, opts...)
	if err != nil {
		return nil, err
	}
	s := &Session{address: address, opts: opts, total: total, wait: r, ended: make(chan struct{}), done: make(chan struct{}), changed: make(chan struct{})}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.running = 1
	s.set(c, nil)
	go s.run(c)
	return s, nil
}

// run keeps the connection.
func (s *Session) run(c *Client) {
	defer s.goroutineEnded()
	defer close(s.ended)
	defer s.set(nil, ErrClosed) // for who waits for a client
	b := backoff{Reconnect: s.wait}
	for {
		s.watch(c)
		_ = c.Close() // a second connection would break the first one
		if c.answered.Load() {
			b.next = 0
		}
		err := c.Err()
		for c = nil; c == nil; {
			if !s.set(nil, err) || sleep(s.ctx, b.wait()) != nil {
				return
			}
			if s.unfinished() >= MaxUnfinished {
				err = fmt.Errorf("%w: %d connections before have not ended, as handlers of theirs do not return", ErrConnectionLost, MaxUnfinished)
				continue
			}
			if c, err = s.dial(); err != nil {
				s.count(func(st *SessionStats) { st.FailedAttempts++ })
			}
		}
		s.lookAll(c)
		if !s.set(c, nil) {
			_ = c.Close()
			return
		}
	}
}

// watch returns when the connection or the session has ended. It ends a connection
// on which no valid answer to a request came within the request timeout after the
// first request went out. The time counts from there: what waits in the queue of the
// writer, or is stuck on its way out, says nothing about the router. When the
// application gives its request up does not matter, nor does it whether it still
// waits for the answer.
func (s *Session) watch(c *Client) {
	sent := c.sent
	var late <-chan time.Time
	for {
		select {
		case <-c.Disconnected():
			return
		case <-s.ctx.Done():
			return
		case <-sent:
			sent, late = nil, time.After(c.cfg.timeout)
		case <-late:
			late = nil
			if !c.answered.Load() {
				c.fail(fmt.Errorf("%w: no valid answer to any request", ErrConnectionLost))
			}
		}
	}
}

func (s *Session) dial() (*Client, error) {
	timeout := config{timeout: defaultTimeout}
	for _, o := range s.opts {
		o(&timeout)
	}
	ctx, cancel := context.WithTimeout(s.ctx, timeout.timeout)
	defer cancel()
	c, err := Dial(ctx, s.address, s.opts...)
	if err != nil {
		return nil, fmt.Errorf("%w: connect again: %w", ErrConnectionLost, err)
	}
	return c, nil
}

// set makes c the client of now, or says why there is none. It returns false when
// the session has ended.
func (s *Session) set(c *Client, err error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c != nil { // also when the session has ended: Done waits for it
		s.running++
		s.clients = append(s.clients, c)
		go func() {
			defer s.goroutineEnded()
			<-c.Done()
			s.mu.Lock()
			defer s.mu.Unlock()
			s.clients = slices.DeleteFunc(s.clients, func(o *Client) bool { return o == c })
			s.stats.Total.LogDropped += c.log.Dropped()
		}()
	}
	if s.ending {
		s.client, s.err = nil, ErrClosed
	} else {
		if s.client, s.err = c, err; c != nil {
			s.stats.Connections++
		}
	}
	close(s.changed)
	s.changed = make(chan struct{})
	return !s.ending
}

// unfinished returns how many clients have not ended.
func (s *Session) unfinished() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.clients)
}

func (s *Session) goroutineEnded() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running--; s.running == 0 {
		close(s.done)
	}
}

// now returns the client, or why there is none and a channel that is closed when
// that changes.
func (s *Session) now() (*Client, <-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nowLocked()
}

func (s *Session) nowLocked() (*Client, <-chan struct{}, error) {
	if s.ending {
		return nil, s.changed, ErrClosed
	}
	if s.client == nil {
		return nil, s.changed, s.err
	}
	if err := s.client.Err(); err != nil { // run is about to notice it
		return nil, s.changed, err
	}
	return s.client, s.changed, nil
}

// SessionState says whether a [Session] has a connection.
type SessionState int

// The states of a session.
const (
	SessionConnected    SessionState = iota + 1 // there is a connection
	SessionReconnecting                         // there is none, and the session tries to make one
	SessionClosed                               // Close or Shutdown was called
)

func (s SessionState) String() string {
	switch s {
	case SessionConnected:
		return "connected"
	case SessionReconnecting:
		return "reconnecting"
	case SessionClosed:
		return "closed"
	}
	return fmt.Sprintf("SessionState(%d)", int(s))
}

// SessionStatus is the state of a [Session] at one moment.
type SessionStatus struct {
	State SessionState
	// Err is why there is no connection: [ErrConnectionLost] with the reason, or
	// [ErrClosed]. It is nil with a connection.
	Err error
	// Connections is how many were made until now, the first included.
	Connections uint64
	// Changed is closed when the state is another one, or the connection: after a
	// connection that was lost and made again in between, too.
	Changed <-chan struct{}
}

// Status returns the state of now, and a channel to wait for the next one. It never
// waits. Being connected says that the router took the connection, and nothing about a
// device behind it.
func (s *Session) Status() SessionStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, changed, err := s.nowLocked()
	st := SessionStatus{State: SessionConnected, Err: err, Connections: s.stats.Connections, Changed: changed}
	switch {
	case s.ending:
		st.State = SessionClosed
	case err != nil:
		st.State = SessionReconnecting
	}
	return st
}

// Client returns the client of the connection of now. Without a connection it fails
// at once, with [ErrNotSent] and the reason: [ErrConnectionLost], or [ErrClosed]
// after Close. It does not wait: see [Session.WaitClient].
//
// Do not close the Client: the session takes that for a lost connection.
func (s *Session) Client() (*Client, error) {
	c, _, err := s.now()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	return c, nil
}

// WaitClient returns the client of the connection of now, and waits for one if
// there is none, until ctx ends or Close.
func (s *Session) WaitClient(ctx context.Context) (*Client, error) {
	for {
		c, changed, err := s.now()
		if err == nil {
			return c, nil
		}
		if s.isEnding() {
			return nil, fmt.Errorf("%w: %w", ErrNotSent, ErrClosed)
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %w; the last error: %w", ErrNotSent, contextError(ctx), err)
		}
	}
}

func (s *Session) isEnding() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ending
}

// Stats returns the counters. They stay readable after Close, and change no more
// after [Session.Done].
func (s *Session) Stats() SessionStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats := s.stats
	for _, c := range s.clients {
		if c != s.client {
			stats.Unfinished++
		}
		now := c.Stats()
		stats.Total.LogDropped += now.LogDropped
		stats.Total.addGauges(now, c.Err() == nil)
	}
	s.total.load(&stats.Total)
	return stats
}

// end makes sure that nothing starts any more, and returns the client that is left to end,
// or why there is none. It is also the one that another call of Shutdown is ending.
func (s *Session) end() (*Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, _, err := s.nowLocked()
	if s.ending && s.client != nil {
		if gone := s.client.Err(); gone == nil || errors.Is(gone, ErrClosed) {
			c, err = s.client, nil
		}
	}
	s.ending = true
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	return c, nil
}

// Close ends the connection and the subscriptions, and connects no more. Like
// [Client.Close] it tells the device nothing about the subscriptions, and does not
// wait for handlers, so that a handler may call it.
//
// Close is safe to call more than once and from multiple goroutines.
func (s *Session) Close() error {
	_, _ = s.end()
	s.cancel()
	<-s.ended
	return nil
}

// Shutdown removes the subscriptions at the device, as [Client.Shutdown] does, and
// then closes the session. Without a connection it fails with [ErrNotSent]: the
// device can still have the subscriptions of the one before. It returns when ctx
// ends at the latest, also while a connection is lost or made again.
//
// It is safe to call more than once and from multiple goroutines: a call during another
// one takes part in it, and the context that ends first closes the connection.
func (s *Session) Shutdown(ctx context.Context) error {
	c, err := s.end()
	if err == nil {
		err = c.Shutdown(ctx)
	}
	s.cancel()
	select {
	case <-s.ended:
	case <-ctx.Done(): // a connection that still closes has the time of a Close
	}
	return err
}

// Done returns a channel that is closed when the session is closed and the last
// handler and logger call returned.
func (s *Session) Done() <-chan struct{} { return s.done }

// Wait waits for [Session.Done] or the end of ctx. A handler must not call it: it
// would wait for itself.
func (s *Session) Wait(ctx context.Context) error { return wait(ctx, s.done) }

// Gap says that a subscription was interrupted. Samples may be missing.
type Gap struct {
	// Since is the time of the last sample before the gap, as the device set it.
	// It is zero when there was none.
	Since time.Time
	// Reason is an error that matches [ErrConnectionLost], [ErrInvalidated] or
	// [ErrRestarted].
	Reason error
}

// Update is what the handler of [Session.Subscribe] gets: a sample, or a gap.
type Update struct {
	Sample Sample
	Gap    *Gap // nil for a sample
}

// SessionSubscription is a subscription that comes back after a lost connection.
type SessionSubscription struct {
	s       *Session
	addr    ams.Addr
	name    string
	req     SubscribeRequest
	handler func(Update)
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	last    time.Time // of the last sample; only the handler of now and run use it

	// What the first subscription found. The next ones have to find the same.
	first *definition

	mu      sync.Mutex
	now     *incarnation // nil while there is none
	closed  bool         // Unsubscribe was called
	err     error
	phase   SubscriptionState        // zero while the device has it
	stats   SessionSubscriptionStats // Lost is of the subscriptions before counted
	counted *Subscription            // the last one that was made
}

// SessionSubscriptionStats counts over all connections.
type SessionSubscriptionStats struct {
	Subscribed uint64 `json:"subscribed"` // times it was made at the device, the first included
	Samples    uint64 `json:"samples"`    // given to the handler
	Gaps       uint64 `json:"gaps"`       // given to the handler

	// Unknown counts the times that it was made again and a router said that the device
	// did not answer, on a connection that stayed. It then waits for the next connection.
	Unknown uint64 `json:"unknown"`

	// Unanswered counts the times that a request to make it again had no answer within
	// the request timeout, on a connection that stayed. It goes on waiting for that
	// answer: see [SubscriptionUnanswered].
	Unanswered uint64 `json:"unanswered"`

	// Lost counts the samples that were dropped by the full queue or the memory limit,
	// also those that no [Sample] has reported. What is missing in a gap is not known,
	// and not in it.
	Lost uint64 `json:"lost"`
}

// SubscriptionState is where a [SessionSubscription] is.
type SubscriptionState int

// The states of a subscription of a session.
const (
	// SubscriptionActive: the device has it, and samples come.
	SubscriptionActive SubscriptionState = iota + 1
	// SubscriptionInterrupted: the connection is lost or the device ended it, and it
	// is being made again, or waits for a connection or for the next attempt.
	SubscriptionInterrupted
	// SubscriptionUnanswered: a request to make it again has had no answer for longer
	// than the request timeout, and the connection is still there. Nothing is sent
	// again, as nobody knows what the device did with that request: it stays like this
	// until the answer comes or the connection ends. An application that does not want
	// to wait closes the [Client] of the session, which then connects again.
	SubscriptionUnanswered
	// SubscriptionUnknown: a router said that the device did not answer such a
	// request. It waits for the next connection of the session, see
	// [SubscriptionUnanswered].
	SubscriptionUnknown
	// SubscriptionEnded: it does not come back. See [SessionSubscription.Err].
	SubscriptionEnded
)

// String returns the name of the state.
func (s SubscriptionState) String() string {
	names := [...]string{"?", "active", "interrupted", "unanswered", "unknown", "ended"}
	if s < 1 || int(s) >= len(names) {
		return fmt.Sprintf("SubscriptionState(%d)", int(s))
	}
	return names[s]
}

// State returns where the subscription is now. Without a call of it nothing is
// reported about a subscription that waits: the handler got one [Gap], and gets the
// next sample when there is one.
func (u *SessionSubscription) State() SubscriptionState {
	select {
	case <-u.done:
		return SubscriptionEnded
	default:
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	switch {
	case u.closed:
		return SubscriptionEnded
	case u.phase == 0:
		return SubscriptionActive
	}
	return u.phase
}

// incarnation is a SessionSubscription on one connection.
type incarnation struct {
	client  *Client
	handle  *Handle
	sub     *Subscription
	invalid chan struct{} // closed when the device says that the handle is
}

// Subscribe subscribes to a symbol of the device at addr, and does so again after
// each interruption. handler gets each sample as with [Device.Subscribe], under the
// same rules, one call at a time.
//
// An interruption is never silent. The handler gets an [Update] with a Gap as soon
// as it is noticed, once, and before any later sample. A device usually sends the
// current value first, so the sample after a gap need not be a change.
//
// The symbol is looked up by its name each time, because a download can move it. The
// subscription ends, and [SessionSubscription.Err] says why:
//   - with [ErrStaleTypes] when the symbol has another type or size than at first,
//     or anything in the definition of its type is different: a member, an offset, a
//     name of an enumeration, also in a type inside it. A [Revision] that is the
//     same does not count as proof, and one that is another does not end it. When
//     the device does not describe the type completely, nothing can be compared, and
//     the subscription ends too. A device without a revision is refused for a type
//     that is not elementary.
//   - with [adscodec.CodeSymbolNotFound] when the name is gone.
//   - with [ErrOverflow] or [ErrHandler], as any subscription.
//
// After an answer with another error, such as that of a PLC that is not started yet,
// it tries again with the waits of [Reconnect]. The device can also end a subscription
// while the connection stays; Beckhoff specifies one sample without data for that, and
// it is treated in the same way.
//
// No request to make it again is repeated while nobody knows what the device did with
// it. The subscription waits for each answer as long as the connection lasts, also
// longer than [WithRequestTimeout]. When a router says that the device did not answer,
// the device may have made a handle or a notification that nobody has: the
// subscription then stays interrupted and comes back on the next connection of the
// session, and [SessionSubscriptionStats] counts that in Unknown. An application that
// wants it back sooner closes the [Client] of the session, which then connects again;
// what the device keeps for the connection before is up to it.
//
// The first subscription is made before Subscribe returns, and its error is
// returned: nothing is tried again then. Group, Offset and Length of r have to be
// zero.
func (s *Session) Subscribe(ctx context.Context, addr ams.Addr, name string, r SubscribeRequest, handler func(Update)) (*SessionSubscription, error) {
	fail := func(err error) (*SessionSubscription, error) {
		return nil, fmt.Errorf("subscribe %s %q: %w", addr, name, err)
	}
	if handler == nil || r.Group != 0 || r.Offset != 0 || r.Length != 0 {
		return fail(fmt.Errorf("%w: no handler, or a group, an offset or a length next to the name", ErrNotSent))
	}
	c, err := s.Client()
	if err != nil {
		return fail(err)
	}
	u := &SessionSubscription{s: s, addr: addr, name: name, req: r, handler: handler, done: make(chan struct{})}
	u.ctx, u.cancel = context.WithCancel(s.ctx)
	in, err := u.subscribe(ctx, c)
	if err != nil {
		u.cancel()
		return fail(err)
	}
	if !s.begin() {
		u.cancel()
		in.release()
		return fail(fmt.Errorf("%w: %w", ErrNotSent, ErrClosed))
	}
	u.now = in
	go u.run(in)
	return u, nil
}

// subscribe makes the subscription on one connection.
func (u *SessionSubscription) subscribe(ctx context.Context, c *Client) (*incarnation, error) {
	d := c.Device(u.addr)
	h, err := d.Open(ctx, u.name)
	if err != nil {
		return nil, err
	}
	in := &incarnation{client: c, handle: h, invalid: make(chan struct{})}
	if err := u.same(ctx, d, h.symbol); err != nil {
		h.release(ctx)
		return nil, err
	}
	ended := false
	in.sub, err = h.Subscribe(ctx, u.req, func(sample Sample) {
		if len(sample.Data) == 0 && h.symbol.Size > 0 && !ended {
			ended = true
			close(in.invalid)
		}
		if !ended {
			u.last = sample.Time
			u.count(func(s *SessionSubscriptionStats) { s.Samples++ })
			u.handler(Update{Sample: sample})
		}
	})
	if err != nil {
		h.release(ctx)
		return nil, err
	}
	u.count(func(s *SessionSubscriptionStats) {
		s.Subscribed++
		if u.counted != nil { // it has ended
			s.Lost += u.counted.Lost()
		}
		u.counted = in.sub
	})
	return in, nil
}

func (u *SessionSubscription) count(add func(*SessionSubscriptionStats)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	add(&u.stats)
}

// same checks that the bytes of the symbol mean what they did at first.
func (u *SessionSubscription) same(ctx context.Context, d *Device, symbol adscodec.Symbol) error {
	now, err := d.define(ctx, symbol)
	if u.first != nil && (errors.Is(err, ErrInvalidAnswer) || errors.Is(err, ErrLimit) && !errors.Is(err, ErrNotSent)) {
		return fmt.Errorf("%w: whether the type is the same is not known: %w", ErrStaleTypes, err) // to ask again gives the same
	}
	if err != nil {
		return err
	}
	if u.first == nil {
		u.first = &now
		return nil
	}
	return u.first.sameBytes(now)
}

// release removes the subscription and the handle at the device, for nobody waits
// for the result.
func (in *incarnation) release() {
	ctx := context.Background()
	if err := in.sub.Unsubscribe(ctx); err != nil && in.client.Err() == nil {
		in.client.logRelease(err)
	}
	in.handle.release(ctx)
}

// run makes the subscription again after each interruption.
func (u *SessionSubscription) run(in *incarnation) {
	u.ended(u.keep(in))
	u.cancel()
	close(u.done)
	u.s.count(func(st *SessionStats) { st.Subscriptions-- })
	u.s.goroutineEnded()
}

// ended notes why the subscription ended: for no reason when it was removed.
func (u *SessionSubscription) ended(err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.err = err
	if u.closed {
		u.err = nil
	}
	u.now = nil
}

// count changes the counters of the session.
func (s *Session) count(change func(*SessionStats)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&s.stats)
}

// begin counts a subscription that starts, unless the session is ending.
func (s *Session) begin() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ending {
		return false
	}
	s.running++
	s.stats.Subscriptions++
	return true
}

// keep returns why the subscription ended.
func (u *SessionSubscription) keep(in *incarnation) error {
	for {
		var reason error
		select {
		case <-in.sub.Done():
			reason = in.sub.Err()
		case <-in.invalid:
			reason = ErrInvalidated
			if in.sub.detach(reason, nil) { // the device has it no more: there is nothing to remove
				in.client.changed(nil)
			}
			<-in.sub.Done()
			in.handle.forget()
		}
		u.count(func(*SessionSubscriptionStats) { u.phase = SubscriptionInterrupted })
		switch {
		case u.stopped():
			return ErrClosed
		case errors.Is(reason, ErrOverflow), errors.Is(reason, ErrHandler):
			in.handle.release(u.ctx)
			return reason
		case errors.Is(reason, ErrRestarted):
			in.handle.forget()
		case !errors.Is(reason, ErrInvalidated) && !errors.Is(reason, ErrConnectionLost): // the application closed the client
			reason = fmt.Errorf("%w: %w", ErrConnectionLost, reason)
		}
		if err := u.report(Gap{Since: u.last, Reason: reason}); err != nil {
			return err
		}
		var err error
		if in, err = u.again(); err != nil {
			return err
		}
	}
}

// stopped reports whether Unsubscribe, Close or Shutdown was called.
func (u *SessionSubscription) stopped() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.closed || u.s.isEnding()
}

// report gives a gap to the handler, which may fail as with a sample.
func (u *SessionSubscription) report(g Gap) (err error) {
	u.count(func(s *SessionSubscriptionStats) { s.Gaps++ })
	returned := make(chan error, 1)
	go func() { // so that runtime.Goexit does not end run
		ok := false
		defer func() {
			if !ok {
				if v := recover(); v != nil {
					returned <- fmt.Errorf("%w: panic of type %T", ErrHandler, v)
				} else {
					returned <- fmt.Errorf("%w: runtime.Goexit", ErrHandler)
				}
			}
		}()
		u.handler(Update{Gap: &g})
		ok = true
		returned <- nil
	}()
	return <-returned
}

// again subscribes on the next connection, or on the one there is, until it works
// or cannot work any more.
func (u *SessionSubscription) again() (*incarnation, error) {
	b := backoff{Reconnect: u.s.wait}
	for {
		c, err := u.s.WaitClient(u.ctx)
		if err != nil {
			return nil, ErrClosed
		}
		// It waits for each answer as long as the connection lasts: an answer that is late
		// says what the device did, and a request that was given up does not. Who asks
		// for the state learns that it waits.
		u.count(func(*SessionSubscriptionStats) { u.phase = SubscriptionInterrupted })
		late := time.AfterFunc(c.cfg.timeout, func() {
			u.count(func(s *SessionSubscriptionStats) { s.Unanswered++; u.phase = SubscriptionUnanswered })
		})
		in, err := u.subscribe(context.WithValue(u.ctx, patient{}, true), c)
		late.Stop()
		if err == nil {
			if closed := !u.back(in); closed {
				in.release()
				<-in.sub.Done()
				return nil, ErrClosed
			}
			return in, nil
		}
		if errors.Is(err, ErrStaleTypes) && !errors.Is(err, ErrRestarted) || errors.Is(err, adscodec.CodeSymbolNotFound) {
			return nil, fmt.Errorf("subscribe %s %q again: %w", u.addr, u.name, err)
		}
		// A router said that no answer came. The device may have the handle or the
		// notification of this attempt, and another attempt on this connection could add one
		// more: nothing is repeated (ADR 0002). On the next connection nothing of this one
		// counts, and after a restart the device has nothing.
		if errors.Is(err, ErrOutcomeUnknown) && !errors.Is(err, ErrRestarted) && c.Err() == nil {
			u.count(func(s *SessionSubscriptionStats) { s.Unknown++; u.phase = SubscriptionUnknown })
			select {
			case <-c.Disconnected():
			case <-u.ctx.Done():
				return nil, ErrClosed
			}
			continue
		}
		if c.Err() == nil && sleep(u.ctx, b.wait()) != nil {
			return nil, ErrClosed
		}
	}
}

// Unsubscribe ends the subscription, also while it is interrupted, and removes it
// at the device if there is a connection. No call of the handler starts after it,
// apart from one that is about to. An error means that the device
// may still have it. Whatever it is, the subscription does not come back.
//
// It does not wait for the handler, so that the handler may call it. It is safe to
// call more than once and from multiple goroutines.
func (u *SessionSubscription) Unsubscribe(ctx context.Context) error {
	in, first := u.close()
	u.cancel()
	if connected := in != nil && in.client.Err() == nil; !first || !connected {
		return nil // there is nothing to remove, or nobody to ask
	}
	return errors.Join(in.sub.Unsubscribe(ctx), in.handle.Close(ctx))
}

// close notes that the subscription is removed, and returns what it had on the connection
// of now, and whether this is the first time.
func (u *SessionSubscription) close() (in *incarnation, first bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	in, first = u.now, !u.closed
	u.closed, u.now = true, nil
	return in, first
}

// back notes that the subscription is there again, unless it was removed meanwhile.
func (u *SessionSubscription) back(in *incarnation) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return false
	}
	u.now, u.phase = in, 0
	return true
}

// Done returns a channel that is closed when the subscription ended for good and
// its last handler call returned.
func (u *SessionSubscription) Done() <-chan struct{} { return u.done }

// Wait waits for [SessionSubscription.Done] or the end of ctx. The handler must not
// call it: it would wait for itself.
func (u *SessionSubscription) Wait(ctx context.Context) error { return wait(ctx, u.done) }

// Stats returns the counters. They stay readable after the end, and the handler may
// call it.
func (u *SessionSubscription) Stats() SessionSubscriptionStats {
	u.mu.Lock()
	defer u.mu.Unlock()
	stats := u.stats
	stats.Lost += u.counted.Lost()
	return stats
}

// Err returns why the subscription ended for good: see [Session.Subscribe], and
// [ErrClosed] when the session was closed. It is nil until Done, and after
// Unsubscribe.
func (u *SessionSubscription) Err() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.err
}
