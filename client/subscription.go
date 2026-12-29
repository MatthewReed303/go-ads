// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/transport"
)

// OverflowPolicy says what happens when the queue of a subscription is full.
type OverflowPolicy int

const (
	// DropOldest drops the oldest sample. It suits values of which only the
	// current one matters.
	DropOldest OverflowPolicy = iota
	// FailOnOverflow ends the subscription with [ErrOverflow]. It suits events
	// and sequences, where a gap must not go unnoticed.
	FailOnOverflow
)

// SubscribeRequest says what to subscribe to. The zero value of every field
// but Length is useful.
type SubscribeRequest struct {
	Group, Offset uint32
	Length        int                // bytes of each sample
	Mode          adscodec.TransMode // TransOnChange when 0
	Cycle         time.Duration      // how often the device looks; 100 ms when 0

	// MaxDelay is how long the device may collect samples. It can then send up to
	// MaxDelay / Cycle of them at once, and QueueSamples has to hold those. The
	// server of this module sends fewer than 150 at once.
	MaxDelay time.Duration

	QueueSamples int // samples waiting for the handler; 256 when 0
	QueueBytes   int // bytes waiting for the handler; 1 MiB when 0
	Overflow     OverflowPolicy

	noCycle bool // send 0 as the cycle
}

// Sample is one value of a subscription.
type Sample struct {
	Time time.Time // set by the device
	Data []byte    // owned by the handler
	Lost uint64    // samples dropped between the last one and this one
}

type subKey struct {
	source ams.Addr
	handle uint32
}

// sampleOverhead is counted for a sample next to its data, so that empty ones
// are not free.
const sampleOverhead = 64

// Subscription is a running device notification.
type Subscription struct {
	c       *Client
	key     subKey
	req     SubscribeRequest
	handler func(Sample)
	done    chan struct{}
	wake    chan struct{} // capacity 1

	mu    sync.Mutex
	queue []Sample
	bytes int
	of    generation
	lost  uint64 // in total
	gap   uint64 // not yet reported in a sample
	ended bool
	err   error
}

// Subscribe asks the device for notifications and calls handler for each
// sample. A device usually sends the current value first.
//
// The handler runs on a goroutine of the subscription, one call at a time and
// in order. It may block and call any method of the client except the Wait
// methods; what it holds up is its own subscription only. Samples wait in a
// bounded queue, see [OverflowPolicy]. A handler that panics or calls
// runtime.Goexit ends its subscription with [ErrHandler].
//
// If Subscribe fails with [ErrOutcomeUnknown], the device may send samples
// until the connection ends. They are counted as unmatched and dropped. That is
// also the error when a router says that the device did not answer; it has the code
// of the router too.
func (d *Device) Subscribe(ctx context.Context, r SubscribeRequest, handler func(Sample)) (*Subscription, error) {
	fail := func(err error) (*Subscription, error) {
		return nil, fmt.Errorf("subscribe %s: %w", d.addr, err)
	}
	r, wire, err := r.prepare(handler)
	if err != nil {
		return fail(err)
	}
	data, err := wire.Append(nil)
	if err != nil {
		return fail(fmt.Errorf("%w: %w", ErrNotSent, err))
	}
	s := d.c.newSubscription(r, handler)
	if err := d.subscribing(ctx, 1, d.adding(s, data)); err != nil {
		return fail(err)
	}
	return s, nil
}

// adding returns the function that sends the encoded request for s.
func (d *Device) adding(s *Subscription, data []byte) func(context.Context) error {
	return func(ctx context.Context) error {
		_, err := d.c.request(ctx, d.addr, adscodec.CmdAddNotification, raw(data), 4, func(r *call, data []byte) error {
			handle, err := adscodec.ParseHandle(data)
			if err != nil {
				return r.invalid(err)
			}
			return d.c.subscribed(r, []*Subscription{s}, []uint32{handle})
		})
		return err
	}
}

// prepare fills in what the caller left out, and returns the request to send.
func (r SubscribeRequest) prepare(handler func(Sample)) (SubscribeRequest, adscodec.AddNotificationRequest, error) {
	r.Mode = cmp.Or(r.Mode, adscodec.TransOnChange)
	r.Cycle = cmp.Or(r.Cycle, 100*time.Millisecond)
	r.QueueSamples = cmp.Or(r.QueueSamples, 256)
	r.QueueBytes = cmp.Or(r.QueueBytes, 1<<20)
	if r.noCycle {
		r.Cycle = 0
	}
	length, err := answerLength(r.Length)
	if err == nil && (handler == nil || r.QueueSamples < 0 || r.QueueBytes < r.Length+sampleOverhead) {
		err = fmt.Errorf("%w: no handler, or a queue that cannot hold one sample", ErrNotSent)
	}
	return r, adscodec.AddNotificationRequest{Group: r.Group, Offset: r.Offset, Length: length, Mode: r.Mode, MaxDelay: r.MaxDelay, Cycle: r.Cycle}, err
}

func (c *Client) newSubscription(r SubscribeRequest, handler func(Sample)) *Subscription {
	return &Subscription{c: c, req: r, handler: handler, done: make(chan struct{}), wake: make(chan struct{}, 1)}
}

// subscribing sends one request that adds n subscriptions, all or none of which
// the client then has.
func (d *Device) subscribing(ctx context.Context, n int, send func(context.Context) error) error {
	if err := d.c.takeSubscriptions(n); err != nil {
		return fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	kept, err := d.addTaken(ctx, n, send)
	d.c.changed(kept)
	return err
}

// addTaken is subscribing after takeSubscriptions. Those that the client does not have
// then are no longer taken. kept is why the device may have them.
func (d *Device) addTaken(ctx context.Context, n int, send func(context.Context) error) (kept, err error) {
	ctx, g := d.hold(ctx)
	made := d.c.holdPruning(g, d.addr)
	expected := d.c.expect(d.addr)
	err = noAnswer(send(ctx))
	expected()
	made(!errors.Is(err, ErrOutcomeUnknown))
	if err != nil {
		d.c.releaseSubscriptions(n)
		if errors.Is(err, ErrOutcomeUnknown) && !errors.Is(err, ErrRestarted) {
			kept = err
		}
	}
	return kept, err
}

// StateSample is one state of a device, see [Device.SubscribeState].
type StateSample struct {
	Time  time.Time // set by the device
	State adscodec.DeviceState

	// Unknown says that the device sent no state. Beckhoff specifies one sample
	// without data for the end of a subscription: nothing comes after it.
	Unknown bool
	Lost    uint64 // samples dropped between the last one and this one
}

// SubscribeState calls handler with the state of the device: the one of now, and
// each that is another. Beckhoff documents it for a PLC. The system service, a
// router and an EtherCAT master refuse it, or never send anything: read their
// [Device.State] now and then.
//
// The device looks every 100 ms, so a state that ends sooner can be missed. A PLC
// whose connection was lost sends nothing either: see [Client.Done].
//
// The rules for the handler are those of [Device.Subscribe].
func (d *Device) SubscribeState(ctx context.Context, handler func(StateSample)) (*Subscription, error) {
	r := SubscribeRequest{Group: adscodec.GroupDeviceState, Length: 4}
	if handler == nil {
		return d.Subscribe(ctx, r, nil)
	}
	return d.Subscribe(ctx, r, func(s Sample) {
		state, err := adscodec.ParseDeviceState(s.Data)
		handler(StateSample{Time: s.Time, State: state, Unknown: err != nil, Lost: s.Lost})
	})
}

// takeSubscriptions begins to add n of them, until changed is called.
func (c *Client) takeSubscriptions(n int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ending {
		return ErrClosed
	}
	if n > c.cfg.limits.Subscriptions-c.subCount {
		return fmt.Errorf("%w: subscriptions", ErrLimit)
	}
	c.subCount += n
	c.changing++
	return nil
}

// changed ends what takeSubscriptions or detach began. kept is why the device may
// still have the subscription, or nil.
func (c *Client) changed(kept error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.kept = cmp.Or(c.kept, kept)
	if c.changing--; c.changing == 0 && c.quiet != nil {
		close(c.quiet)
		c.quiet = nil
	}
}

// open returns [ErrClosed] when [Client.Shutdown] or Close was called.
func (c *Client) open() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ending {
		return ErrClosed
	}
	return nil
}

func (c *Client) releaseSubscriptions(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.subCount -= n
}

// subscribed starts subscriptions that the device confirmed with these handles,
// all or none. The reader calls it before the next frame, which may have the
// first sample. Those that came before are the first ones.
func (c *Client) subscribed(r *call, subs []*Subscription, handles []uint32) error {
	came, err := c.confirmed(r, subs, handles)
	for i, samples := range came {
		for _, s := range samples {
			subs[i].push(s)
		}
	}
	return err
}

func (c *Client) confirmed(r *call, subs []*Subscription, handles []uint32) ([][]adscodec.Sample, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return nil, r.failed(c.err)
	}
	seen := make(map[uint32]bool, len(handles))
	for _, handle := range handles {
		if seen[handle] || c.subs[subKey{r.target, handle}] != nil {
			return nil, r.invalid(fmt.Errorf("notification handle %d is in use", handle))
		}
		seen[handle] = true
	}
	came := make([][]adscodec.Sample, len(subs))
	for i, s := range subs {
		s.key, s.of = subKey{r.target, handles[i]}, r.of
		c.subs[s.key] = s
		if came[i] = c.takeLocked(s.key); len(c.early.used) < maxUsed {
			c.early.used[s.key] = true
		}
		c.startLocked(false, s.run)
	}
	return came, nil
}

// push adds a sample; the reader calls it.
func (s *Subscription) push(in adscodec.Sample) {
	if len(in.Data) > s.req.Length {
		s.c.count(nMalformed, "malformed", fmt.Errorf("sample of %d bytes, %d were asked for", len(in.Data), s.req.Length))
		return
	}
	switch queued, full := s.put(in); {
	case full:
		s.stop(ErrOverflow)
	case queued:
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

// put adds a sample to the queue. full says that it has no room for it, and that the
// subscription ends for that.
func (s *Subscription) put(in adscodec.Sample) (queued, full bool) {
	cost := len(in.Data) + sampleOverhead
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return false, false
	}
	for len(s.queue) >= s.req.QueueSamples || s.bytes+cost > s.req.QueueBytes || !s.c.reserve(int64(cost)) {
		s.lose()
		if s.req.Overflow == FailOnOverflow {
			return false, true
		}
		if len(s.queue) == 0 { // the memory of the client is used up by others
			return false, false
		}
		s.dropFirst()
	}
	s.bytes += cost
	s.queue = append(s.queue, Sample{Time: in.Time, Data: bytes.Clone(in.Data), Lost: s.gap})
	s.gap = 0
	return true, false
}

// lost1 counts a sample that the client had no memory to read.
func (s *Subscription) lost1() {
	s.loseOne()
	if s.req.Overflow == FailOnOverflow {
		s.stop(ErrOverflow)
	}
}

func (s *Subscription) loseOne() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.lose()
	}
}

func (s *Subscription) lose() {
	s.lost++
	s.gap++
	s.c.add(nLost, 1)
}

// dropFirst removes the first sample and keeps the gap it reported.
func (s *Subscription) dropFirst() {
	first := s.queue[0]
	s.takeFirst()
	if len(s.queue) > 0 {
		s.queue[0].Lost += first.Lost + s.gap
		s.gap = 0
	} else {
		s.gap += first.Lost
	}
}

func (s *Subscription) takeFirst() Sample {
	first := s.queue[0]
	s.queue[0] = Sample{}
	s.queue = s.queue[1:]
	cost := len(first.Data) + sampleOverhead
	s.bytes -= cost
	s.c.memory.Add(-int64(cost))
	return first
}

// run calls the handler until the subscription ends.
func (s *Subscription) run() {
	defer func() {
		s.c.releaseSubscriptions(1)
		close(s.done)
	}()
	for {
		next, has, ended := s.next()
		switch {
		case ended:
			return
		case has:
			s.call(next)
		default:
			<-s.wake
		}
	}
}

// next takes the first sample of the queue, if it has one and the subscription lasts.
func (s *Subscription) next() (next Sample, has, ended bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended || len(s.queue) == 0 {
		return next, false, s.ended
	}
	return s.takeFirst(), true, false
}

func (s *Subscription) call(sample Sample) {
	returned := false
	defer func() {
		if !returned { // a panic, or runtime.Goexit when recover returns nil
			if v := recover(); v != nil {
				s.stop(fmt.Errorf("%w: panic of type %T", ErrHandler, v))
			} else {
				s.stop(fmt.Errorf("%w: runtime.Goexit", ErrHandler))
			}
		}
	}()
	s.handler(sample)
	returned = true
}

// end ends delivery. Whoever takes a subscription out of the map of the client
// calls it, so this happens once.
func (s *Subscription) end(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended, s.err = true, err
	for len(s.queue) > 0 {
		s.takeFirst()
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// detach ends the subscription in the client and reports whether this call did.
// Then the caller has to tell the device, and to call changed; or background
// does, on a goroutine of its own.
func (s *Subscription) detach(err error, background func()) bool {
	mine := s.c.take(s, background)
	if mine {
		s.end(err)
	}
	return mine
}

// stop ends a subscription that failed, and tells the device in the
// background.
func (s *Subscription) stop(err error) {
	s.detach(err, func() {
		err := s.delete(context.Background())
		if err != nil {
			s.c.logRelease(err)
		}
		s.c.changed(err)
	})
}

func (s *Subscription) delete(ctx context.Context) error {
	d := Device{s.c, s.key.source}
	defer s.c.holdPruning(s.of, d.addr)(true)
	err := d.empty(s.of.in(ctx), "unsubscribe", adscodec.CmdDeleteNotification, raw(adscodec.AppendHandle(nil, s.key.handle)))
	if errors.Is(err, ErrRestarted) {
		return nil // the device has it no more
	}
	return err
}

// Unsubscribe ends the subscription and tells the device. Samples in the queue
// are dropped, and the handler is not called again; a call in progress goes
// on, see [Subscription.Wait]. The handler may call Unsubscribe.
//
// An error means that the device may go on sending; its samples are dropped.
// Unsubscribe is safe to call more than once and from multiple goroutines;
// only the first call sends something.
func (s *Subscription) Unsubscribe(ctx context.Context) error {
	if !s.detach(nil, nil) {
		return nil
	}
	err := s.delete(ctx)
	s.c.changed(err)
	return err
}

// Shutdown ends all subscriptions, tells the device, and then ends the
// connection as [Client.Close] does. Use it at the orderly end of a program or
// of a connection: a device can keep the subscriptions of a connection that
// ended, and send samples to nobody or collect them.
//
// Subscriptions end with [ErrClosed], and new ones are refused with it. Shutdown
// waits for those that are being added or removed at this moment. Other requests
// go on until the connection ends. It does not release handles of symbols, and
// does not wait for notification handlers, so that a handler may call it.
//
// The connection is closed in any case, at the latest when ctx ends, and Shutdown
// returns then: also when the connection was ending before, by itself or by a Close
// that still waits. With [WithRegistration] the port is given back to the router, and
// when the router has not confirmed that before ctx ends, or within a second, the
// connection is closed all the same and the error is [ErrPortKept], with that of ctx
// in it when ctx ended: nothing of the client is left then, and the router frees the
// port when it sees the end of the connection. The log of the client has ended with
// the connection by then: the error is the only place that says it. A connection
// that waits for application code when it closes, as that of package adsmqtt does for
// its function of events, is closed with ctx and waits no longer than that. One of
// [WithDialer] or of a serial line that takes longer to close goes on by itself, and the
// error says so, up to half a second after ctx ended. Any other error
// means that a device may have kept a subscription: it did not confirm a removal,
// ctx ended first, or the connection was lost or closed before. That can also be a
// subscription from before Shutdown, for which [Device.Subscribe] or
// [Subscription.Unsubscribe] has failed. When the requests or the memory of [Limits]
// are used up, Shutdown waits until ctx ends. It is safe to call
// more than once and from multiple goroutines.
func (c *Client) Shutdown(ctx context.Context) error {
	err := c.unsubscribeAll(ctx)
	c.closeWithin(ctx)
	c.fail(ErrClosed)
	// The connection can be closing already, by its reader or by a Close elsewhere, and
	// that waits for as long as a Close does: closing it again with ctx gives this call
	// the time of ctx, and it waits no longer for what the other one waits for.
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		c.wg.Wait()
	}()
	select {
	case <-stopped:
	case <-ctx.Done():
		// Also when a port is being given back to the router: the time of ctx is all
		// that Shutdown has, and what the router has not confirmed by then is said below.
		_ = c.conn.CloseContext(ctx)
	}
	if err != nil {
		err = fmt.Errorf("shutdown: a device may have kept subscriptions: %w", err)
	}
	if ended := contextError(ctx); ended != nil && c.conn.Closing() {
		err = errors.Join(err, fmt.Errorf("shutdown: %w: %w", transport.ErrClosing, ended))
	}
	if kept := c.portKept(ctx); kept != nil {
		return errors.Join(err, fmt.Errorf("shutdown: %w", kept))
	}
	return err
}

// portKept returns [ErrPortKept] when the end of the connection asked the router to take
// a port back and the router did not confirm it: the time was that of ctx, or the second
// that a router has.
func (c *Client) portKept(ctx context.Context) error {
	if !c.askedBack() || c.returned.Load() {
		return nil
	}
	if err := contextError(ctx); err != nil {
		return fmt.Errorf("%w: port %d: %w", ErrPortKept, c.local.Port, err)
	}
	return fmt.Errorf("%w: port %d: the router did not confirm within %v", ErrPortKept, c.local.Port, transport.GiveBack)
}

// unsubscribeAll removes subscriptions until there are none. It returns the first
// reason why a device may have kept one.
func (c *Client) unsubscribeAll(ctx context.Context) error {
	for {
		subs, quiet, done, err := c.remaining()
		if done {
			return err
		}

		if len(subs) > 0 {
			c.removeAll(ctx, subs)
			continue
		}
		select {
		case <-quiet:
		case <-c.dead:
		case <-ctx.Done():
			c.mu.Lock()
			defer c.mu.Unlock()
			return cmp.Or(c.kept, contextError(ctx))
		}
	}
}

// removals is how many requests of removeAll are on their way at a time.
const removals = 16

func (c *Client) removeAll(ctx context.Context, subs []*Subscription) {
	// First all of them end here: the samples in their queues can hold the memory
	// that a request needs.
	subs = slices.DeleteFunc(subs, func(s *Subscription) bool { return !s.detach(ErrClosed, nil) })
	next := make(chan *Subscription)
	var workers sync.WaitGroup
	for range min(removals, len(subs), max(1, c.cfg.limits.Requests/2)) {
		workers.Go(func() {
			for s := range next {
				c.changed(s.remove(ctx))
			}
		})
	}
	for _, s := range subs {
		next <- s
	}
	close(next)
	workers.Wait()
}

// remove is delete that waits for a free request, or for memory.
func (s *Subscription) remove(ctx context.Context) error {
	for {
		err := s.delete(ctx)
		if !errors.Is(err, ErrLimit) || !errors.Is(err, ErrNotSent) {
			return err
		}
		select {
		case <-time.After(10 * time.Millisecond):
		case <-s.c.dead:
			return err
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", err, contextError(ctx))
		}
	}
}

// Done returns a channel that is closed when the subscription ended and its
// handler returned.
func (s *Subscription) Done() <-chan struct{} { return s.done }

// Wait waits for [Subscription.Done] or the end of ctx. The handler must not
// call it: it would wait for itself.
func (s *Subscription) Wait(ctx context.Context) error { return wait(ctx, s.done) }

// Err returns why the subscription ended: [ErrOverflow], [ErrHandler], [ErrRestarted],
// or the error of the connection. It is nil while it runs and after Unsubscribe.
func (s *Subscription) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Lost returns the number of samples dropped so far. It counts at once, not
// with the next sample.
func (s *Subscription) Lost() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lost
}

// take removes s from the subscriptions of the client, and reports whether it was there.
// background then runs on a goroutine of the client.
func (c *Client) take(s *Subscription, background func()) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.subs[s.key] != s {
		return false
	}
	delete(c.subs, s.key)
	c.changing++
	if background != nil {
		c.startLocked(true, background)
	}
	return true
}

// askedBack reports whether the end of the connection asked the router to take a port back.
func (c *Client) askedBack() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hangUp != nil
}

// closeWithin gives a connection that waits for application code when it closes until ctx
// ends.
func (c *Client) closeWithin(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.within = ctx
}

// remaining returns the subscriptions that are left to remove, and a channel that is
// closed when none is being added or removed. done says that there is nothing left, with
// the first reason why a device may have kept one.
func (c *Client) remaining() (subs []*Subscription, quiet chan struct{}, done bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ending = true
	if c.err != nil || len(c.subs) == 0 && c.changing == 0 {
		err = c.kept
		if err == nil && !errors.Is(c.err, ErrClosed) {
			err = c.err
		}
		return nil, nil, true, err
	}
	subs = slices.Collect(maps.Values(c.subs))
	if c.quiet == nil && c.changing > 0 {
		c.quiet = make(chan struct{})
	}
	return subs, c.quiet, false, nil
}
