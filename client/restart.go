// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// ErrNoRestartCounter reports a device that does not count its starts, so that nothing
// tells whether it restarted.
var ErrNoRestartCounter = errors.New("ads: the device does not count its starts")

// DefaultRestartInterval is how often [Session.WatchRestarts] looks.
const DefaultRestartInterval = 2 * time.Second

// restartPoll is how often [Session.Restart] looks whether the device is back.
const restartPoll = 500 * time.Millisecond

// Restart is a restart of a device that was seen.
type Restart struct {
	Device        ams.NetID
	Before, After adscodec.SystemState // the last look before it, and the first after it
}

// starts is what a session knows about the starts of one device. Whoever looks has the
// place in busy, so that no answer is compared with a newer one.
type starts struct {
	busy  chan struct{} // capacity 1
	known bool
	last  adscodec.SystemState
}

func (s *Session) startsOf(id ams.NetID) *starts {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starts == nil {
		s.starts = map[ams.NetID]*starts{}
	}
	if s.starts[id] == nil {
		s.starts[id] = &starts{busy: make(chan struct{}, 1)}
	}
	return s.starts[id]
}

// look reads the state of the system service. When it shows a restart since the last
// look of the session, everything that c has of the device is of no use any more.
func (s *Session) look(ctx context.Context, c *Client, id ams.NetID) (adscodec.SystemState, error) {
	p := s.startsOf(id)
	select {
	case p.busy <- struct{}{}:
	case <-ctx.Done():
		return adscodec.SystemState{}, fmt.Errorf("%w: %w", ErrNotSent, contextError(ctx))
	}
	defer func() { <-p.busy }()
	now, err := c.SystemService(id).State(ctx)
	if err != nil {
		return now, err
	}
	if p.known && now.RestartedSince(p.last) {
		c.restarted(id)
	}
	p.last, p.known = now, true
	return now, nil
}

// lookAll looks at the devices that are watched before c is given to anybody: what is
// opened on a connection is not from before a restart that broke the one before.
func (s *Session) lookAll(c *Client) {
	watched := s.watching()
	var all sync.WaitGroup
	for _, id := range watched {
		all.Go(func() { _, _ = s.look(s.ctx, c, id) }) // the watch finds out why it fails
	}
	all.Wait()
}

// watching returns the devices that are watched now.
func (s *Session) watching() []ams.NetID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.watched)
}

// RestartWatch is a running [Session.WatchRestarts].
type RestartWatch struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// Stop ends the watch and does not wait for its handler, which may call it.
func (w *RestartWatch) Stop() { w.cancel() }

// Done returns a channel that is closed when the watch has ended, by Stop or with its
// session, and its last handler call returned.
func (w *RestartWatch) Done() <-chan struct{} { return w.done }

// WatchRestarts finds out when TwinCAT starts again on a device while the connection
// stays, as behind a router or a gateway. It reads the state of the system service
// again and again, [DefaultRestartInterval] when every is 0: that is one request each
// time, which nothing else asks for.
//
// A restart is another restart index, or another count of starts, than at the last look;
// see [adscodec.SystemState.RestartedSince]. Then everything ends that the session has of
// the device, at each of its AMS ports: symbol and method handles, variables, type
// tables, operations with files, and subscriptions. Using one gives [ErrRestarted] with
// [ErrNotSent], and nothing is sent. A request that is on its way ends with ErrRestarted
// and [ErrOutcomeUnknown], and its answer is dropped. Other devices behind the same
// router are not concerned.
//
// Nothing is opened again and no change is repeated. Only a [Session.Subscribe] comes
// back, with a [Gap] before the next sample.
//
// Between the restart and the next look, what the session has is not refused here, but
// at most by the device. A [Handle] does not check anything; [Variable.Write] checks the
// revision of the program, which can be the same after a restart.
//
// handler, which can be nil, is told of each restart, also of one that broke the
// connection. It is called on a goroutine of the watch and holds up the next look. The
// first look is made before WatchRestarts returns, and its error is returned: a device
// without this state cannot be watched. Errors of later looks are not: the device may be
// starting. But when a look gets no answer, and nothing else came over the connection
// since, the session gives that connection up.
func (s *Session) WatchRestarts(ctx context.Context, id ams.NetID, every time.Duration, handler func(Restart)) (*RestartWatch, error) {
	fail := func(err error) (*RestartWatch, error) {
		return nil, fmt.Errorf("watch restarts of %s: %w", id, err)
	}
	if every == 0 {
		every = DefaultRestartInterval
	}
	if every < 0 {
		return fail(fmt.Errorf("%w: every %v", ErrNotSent, every))
	}
	c, err := s.Client()
	if err != nil {
		return fail(err)
	}
	last, err := s.look(ctx, c, id)
	if err != nil {
		return fail(err)
	}
	if !last.CountsStarts() {
		return fail(ErrNoRestartCounter)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ending {
		return fail(fmt.Errorf("%w: %w", ErrNotSent, ErrClosed))
	}
	s.running++
	s.watched = append(s.watched, id)
	w := &RestartWatch{done: make(chan struct{})}
	ctx, w.cancel = context.WithCancel(s.ctx)
	go func() {
		defer s.goroutineEnded()
		defer close(w.done)
		defer s.unwatch(id)
		defer w.cancel()
		s.watchRestarts(ctx, id, every, last, handler)
	}()
	return w, nil
}

func (s *Session) unwatch(id ams.NetID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.Index(s.watched, id)
	s.watched = slices.Delete(s.watched, i, i+1)
}

func (s *Session) watchRestarts(ctx context.Context, id ams.NetID, every time.Duration, last adscodec.SystemState, handler func(Restart)) {
	for sleep(ctx, every) == nil {
		c, err := s.WaitClient(ctx)
		if err != nil {
			return
		}
		heard := c.heard.Load()
		now, err := s.look(ctx, c, id)
		if err != nil {
			if ctx.Err() == nil && errors.Is(err, ErrTimeout) && c.heard.Load() == heard {
				c.fail(fmt.Errorf("%w: no answer about the state of %s, and nothing else came", ErrConnectionLost, id))
			}
			continue
		}
		if now.RestartedSince(last) && handler != nil {
			handler(Restart{id, last, now})
		}
		last = now
	}
}

// Restart asks the system service of a device to start TwinCAT again, in run mode, or in
// config mode with config. That stops every PLC program of the device, and with it
// possibly a machine. It returns the state after the restart.
//
// It reads the state first, and sends nothing when the device does not count its starts
// ([ErrNoRestartCounter]). The request is sent once. Then it waits until the count is
// another one and the device is in the mode, over lost connections too, as long as ctx
// allows. When ctx ends first, the error matches [ErrOutcomeUnknown]: the device may
// restart all the same, or have done so. Everything that the session has of the device
// ends, as with [Session.WatchRestarts], when the restart is seen.
func (s *Session) Restart(ctx context.Context, id ams.NetID, config bool) (adscodec.SystemState, error) {
	fail := func(err error) (adscodec.SystemState, error) {
		return adscodec.SystemState{}, fmt.Errorf("restart %s: %w", id, err)
	}
	ask, want := adscodec.StateReset, adscodec.StateRun
	if config {
		ask, want = adscodec.StateReconfig, adscodec.StateConfig
	}
	c, err := s.Client()
	if err != nil {
		return fail(err)
	}
	before, err := s.look(ctx, c, id)
	if err != nil {
		return fail(&notDone{"restart", "read the state", err})
	}
	if !before.CountsStarts() {
		return fail(fmt.Errorf("%w: %w", ErrNotSent, ErrNoRestartCounter))
	}
	if err := c.SystemService(id).Device().WriteControl(ctx, ask, 0, nil); err != nil && !errors.Is(noAnswer(err), ErrOutcomeUnknown) {
		return fail(err)
	}
	err = nil
	restarted := false
	for {
		if sleep(ctx, restartPoll) == nil {
			c, err = s.WaitClient(ctx)
		}
		if ctx.Err() != nil || err != nil {
			seen := "no restart was seen"
			if restarted {
				seen = "it restarted, and is not in the state " + want.String()
			}
			if err = contextError(ctx); err == nil {
				err = ErrClosed
			}
			return fail(fmt.Errorf("%w: the request was sent, and %s: %w", ErrOutcomeUnknown, seen, err))
		}
		now, busy := s.look(ctx, c, id)
		if busy != nil {
			continue // it is starting
		}
		restarted = restarted || now.RestartedSince(before)
		if restarted && now.ADS == want {
			return now, nil
		}
	}
}
