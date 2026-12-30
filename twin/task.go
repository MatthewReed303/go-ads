// SPDX-License-Identifier: MIT

package twin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/internal/events"
	"github.com/otfabric/go-ads/server"
)

// MinPeriod is the shortest period of a task.
const MinPeriod = time.Millisecond

// Task is a function that runs in a cycle.
type Task struct {
	t      *Twin
	name   string
	period time.Duration
	fn     func(*Step) error

	// With t.mu held:
	next    time.Duration // when the next step is due
	quit    chan struct{} // of the goroutine in real time; nil when the task does not run
	running bool
	busy    bool  // a step has not returned, also one that is given up
	step    *Step // the last one
	stats   TaskStats
}

// TaskStats says what a task did.
type TaskStats struct {
	Steps   uint64 // that began
	Missed  uint64 // periods that were left out because a step took too long
	Running bool   // false after a failed step and after Stop
	Err     error  // of the step that failed last
}

// Every adds a task: fn runs now and then once in each period. In simulated time, now is
// when [Twin.Advance] is called next, and tasks that are due together run in the order in
// which they were added.
//
// What fn sets is applied when it returns nil. When it returns an error, panics, ends its
// goroutine or takes too long, nothing is, and the task stops: an [Event] has the reason,
// and the other tasks go on. [Task.Start] starts it again.
//
// A step never begins before the last one of the task has ended. In real time, the
// periods that pass meanwhile are left out and counted.
//
// Clients can write while a step runs. What the step sets goes over that, and what it does
// not set stays as the client wrote it.
func (t *Twin) Every(name string, period time.Duration, fn func(*Step) error) (*Task, error) {
	if name == "" || fn == nil || period < MinPeriod {
		return nil, fmt.Errorf("%w %q: it needs a name, a function and a period of at least %v", ErrTask, name, MinPeriod)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case t.closed:
		return nil, ErrClosed
	case t.names[name]:
		return nil, fmt.Errorf("%w %q: there is one with that name", ErrTask, name)
	case len(t.tasks) >= t.limits.Tasks:
		return nil, fmt.Errorf("%w: more than %d tasks", ErrLimit, t.limits.Tasks)
	}
	k := &Task{t: t, name: name, period: period, fn: fn, next: t.nowLocked()}
	t.names[name] = true
	t.tasks = append(t.tasks, k)
	k.startLocked()
	return k, nil
}

// Start starts a task that stopped. Its next step comes a period after the last one, or
// now when that has passed. It fails while a step that was given up still runs. It does
// nothing for a task that runs.
func (k *Task) Start() error {
	k.t.mu.Lock()
	defer k.t.mu.Unlock()
	switch {
	case k.t.closed:
		return ErrClosed
	case k.running:
		return nil
	case k.busy:
		return fmt.Errorf("%w %q: its last step still runs", ErrTask, k.name)
	}
	k.next = max(k.next, k.t.nowLocked())
	k.startLocked()
	return nil
}

// Stop stops a task. A step that runs is cancelled, and nothing of it is applied.
func (k *Task) Stop() {
	k.t.mu.Lock()
	defer k.t.mu.Unlock()
	k.haltLocked()
}

// Stats says what the task did so far.
func (k *Task) Stats() TaskStats {
	k.t.mu.Lock()
	defer k.t.mu.Unlock()
	s := k.stats
	s.Running = k.running
	return s
}

func (k *Task) startLocked() {
	k.running = true
	if !k.t.simulated {
		quit := make(chan struct{})
		k.quit = quit
		k.t.spawnLocked(func() { k.loop(quit) })
	}
}

func (k *Task) haltLocked() {
	if !k.running {
		return
	}
	k.running = false
	if k.quit != nil {
		close(k.quit)
		k.quit = nil
	}
	if k.step != nil {
		k.step.end(ErrStopped)
	}
}

// failLocked stops the task because of a step.
func (k *Task) failLocked(at time.Duration, err error) {
	k.haltLocked()
	k.stats.Err = err
	k.t.events.add(Event{Time: at, Kind: TaskFailed, Task: k.name, Err: err})
}

// loop runs the steps in real time, until quit is closed.
func (k *Task) loop(quit chan struct{}) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-quit:
		case <-timer.C:
		}
		s, wait, ok := k.due(quit)
		if !ok {
			return
		}
		if s == nil {
			timer.Reset(wait)
			continue
		}
		budget := time.NewTimer(k.t.budget)
		select {
		case <-s.ended:
		case <-budget.C:
			k.giveUp(s, ErrBudget)
		}
		budget.Stop()
		timer.Reset(0)
	}
}

// due begins the step that is due in real time, or returns how long to wait for it. ok is
// false when the task has ended, or began again without quit.
func (k *Task) due(quit chan struct{}) (s *Step, wait time.Duration, ok bool) {
	k.t.mu.Lock()
	defer k.t.mu.Unlock()
	if k.quit != quit { // it can end after the timer too
		return nil, 0, false
	}
	late := k.t.nowLocked() - k.next
	if late < 0 {
		return nil, -late, true
	}
	missed := late / k.period
	k.stats.Missed += uint64(missed)
	k.next += missed * k.period
	return k.beginLocked(), 0, true
}

// beginLocked starts the step that is due.
func (k *Task) beginLocked() *Step {
	s := k.t.newStep(k.next)
	s.count = k.stats.Steps
	k.stats.Steps++
	k.next += k.period
	k.step, k.busy = s, true
	k.t.spawnLocked(func() {
		s.run(k.fn, func(err error) {
			k.t.mu.Lock()
			defer k.t.mu.Unlock()
			k.busy = false
			if err != nil && k.running && k.step == s {
				k.failLocked(s.time, err)
			}
		})
	})
	return s
}

// giveUp ends a step that takes too long.
func (k *Task) giveUp(s *Step, why error) {
	k.t.mu.Lock()
	defer k.t.mu.Unlock()
	if s.end(why) {
		k.failLocked(s.time, why)
	}
}

// Advance lets simulated time pass, and runs the steps that are due until then, the end
// included. The steps run one after another. It returns when [Options].Events has had the events of
// all of them, and with the errors of the steps that failed.
//
// When ctx ends, the step that runs is given up as one that takes too long, and the time
// stays there. There is no other limit of time, so that a slow machine changes nothing. A step
// must not call Advance.
func (t *Twin) Advance(ctx context.Context, d time.Duration) error {
	if !t.simulated {
		return errors.New("twin: Advance is for Options.Simulated")
	}
	if d < 0 {
		return errors.New("twin: time does not go back")
	}
	select {
	case t.advancing <- struct{}{}:
		defer func() { <-t.advancing }()
	case <-ctx.Done():
		return ctx.Err()
	}
	until := t.Now()
	if d > math.MaxInt64/2-until {
		return fmt.Errorf("%w: too much time", ErrLimit)
	}
	until += d
	var failed []error
	for {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failed, err)...)
		}
		k, s, err := t.nextStep(until)
		if err != nil || s == nil {
			return errors.Join(append(failed, err)...)
		}
		select {
		case <-s.ended:
		case <-ctx.Done():
			k.giveUp(s, ErrBudget)
		}
		if err := s.failure(); err != nil && !errors.Is(err, ErrStopped) {
			failed = append(failed, fmt.Errorf("task %q at %v: %w", k.name, s.time, err))
			if err := t.events.flush(ctx); err != nil {
				return errors.Join(append(failed, err)...)
			}
		}
	}
}

// nextStep begins the step that is due first, and sets the clock to it. Without one, the
// clock goes to until.
func (t *Twin) nextStep(until time.Duration) (*Task, *Step, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, nil, ErrClosed
	}
	var first *Task
	for _, k := range t.tasks {
		if k.running && k.next <= until && (first == nil || k.next < first.next) {
			first = k
		}
	}
	if first == nil {
		t.now = until
		return nil, nil, nil
	}
	t.now = max(t.now, first.next)
	return first, first.beginLocked(), nil
}

// Do runs fn once as a step, now, and returns its error: to look at values or to set some
// together. When ctx ends first, nothing of it is applied.
func (t *Twin) Do(ctx context.Context, fn func(*Step) error) error {
	s := t.once(fn)
	if s == nil {
		return ErrClosed
	}
	select {
	case <-s.ended:
	case <-ctx.Done():
		s.end(fmt.Errorf("%w: %w", ErrBudget, ctx.Err()))
	case <-t.ctx.Done():
		s.end(ErrClosed)
	}
	<-s.ended
	return s.failure()
}

// once begins a step of no task, or returns nil when the twin is closed.
func (t *Twin) once(fn func(*Step) error) *Step {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil
	}
	s := t.newStep(t.nowLocked())
	t.spawnLocked(func() { s.run(fn, func(error) {}) })
	return s
}

// Step is one run of a task. It is for the function that got it, until that returns.
type Step struct {
	t      *Twin
	ctx    context.Context
	cancel context.CancelFunc
	time   time.Duration
	count  uint64
	ended  chan struct{} // closed when the step was applied or refused

	mu     sync.Mutex
	over   bool // nothing is applied any more
	values []server.Value
	bytes  int
	err    error // the first
}

func (t *Twin) newStep(at time.Duration) *Step {
	s := &Step{t: t, time: at, ended: make(chan struct{})}
	s.ctx, s.cancel = context.WithCancel(t.ctx)
	return s
}

// Context ends when the step is given up or stopped.
func (s *Step) Context() context.Context { return s.ctx }

// Time is when the step was due, since the start of the twin. Values that depend on
// nothing else are the same in every run.
func (s *Step) Time() time.Duration { return s.time }

// Count is how many steps the task had before.
func (s *Step) Count() uint64 { return s.count }

// run calls fn and applies what it set. after gets the error of the step before ended is
// closed.
func (s *Step) run(fn func(*Step) error, after func(error)) {
	err, returned := error(nil), false
	defer func() { // fn can end the goroutine
		if !returned {
			err = ErrPanic
			if p := recover(); p != nil {
				err = fmt.Errorf("%w: panic: %s", ErrPanic, events.Text(fmt.Sprint(p)))
			}
		}
		err, first := s.apply(err)
		after(err)
		s.cancel()
		if first {
			close(s.ended)
		}
	}()
	err = fn(s)
	returned = true
}

// apply ends the step. It sets the values when nothing failed. first is false for a step
// that was ended before.
func (s *Step) apply(err error) (result error, first bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.over {
		return s.err, false
	}
	s.over = true
	// What Get and Set found comes first: a panic can come from a zero that they gave.
	if s.err != nil && err != nil {
		err = fmt.Errorf("%w; then: %w", s.err, err)
	} else if s.err != nil {
		err = s.err
	}
	if err == nil && len(s.values) > 0 {
		err = s.t.srv.SetValues(s.values...)
	}
	s.err, s.values = err, nil
	return err, true
}

// end gives a step up, and reports whether it still ran.
func (s *Step) end(why error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.over {
		return false
	}
	s.over, s.values, s.err = true, nil, why
	s.cancel()
	close(s.ended)
	return true
}

func (s *Step) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *Step) fail(name string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil && !s.over {
		s.err = fmt.Errorf("%s: %w", events.Text(name), err)
	}
}

// find returns a symbol with the types that it belongs to.
func (s *Step) find(name string) (*adscodec.Types, adscodec.Symbol, error) {
	types := s.t.srv.Types()
	v, ok := s.t.srv.Lookup(name)
	if !ok {
		return nil, v, adscodec.CodeSymbolNotFound
	}
	v.Type = types.TypeOf(v)
	return types, v, nil
}

// Get returns the value of a symbol, or of a part of one such as "Main.motors[1].speed",
// as the Go type T: see [adscodec.Bind] for those that fit.
//
// It is the value in the device now, without what this step has set. When there is none, or
// T does not fit, it returns the zero value and the step fails, whatever its function
// returns.
func Get[T any](s *Step, name string) T {
	v, err := get[T](s, name)
	if err != nil {
		s.fail(name, err)
	}
	return v
}

func get[T any](s *Step, name string) (v T, err error) {
	types, symbol, err := s.find(name)
	if err != nil {
		return v, err
	}
	b, err := adscodec.Bind[T](types, symbol)
	if err != nil {
		return v, err
	}
	data, err := s.t.srv.Value(name)
	if err == nil {
		v, err = b.Decode(data)
	}
	return v, err
}

// Set sets the value of a symbol, or of a part of one, at the end of the step. T is as for
// [Get], or any with a value for [adscodec.Types.Encode]. When it does not fit, the step
// fails, whatever its function returns.
func Set[T any](s *Step, name string, v T) {
	data, err := encoded(s, name, v)
	if err == nil {
		err = s.set(name, data)
	}
	if err != nil {
		s.fail(name, err)
	}
}

func encoded[T any](s *Step, name string, v T) ([]byte, error) {
	types, symbol, err := s.find(name)
	if err != nil {
		return nil, err
	}
	if v, ok := any(&v).(*any); ok {
		return types.EncodeSymbol(symbol, *v)
	}
	b, err := adscodec.Bind[T](types, symbol)
	if err != nil {
		return nil, err
	}
	return b.Encode(v)
}

func (s *Step) set(name string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.t.limits
	switch {
	case s.over:
		return nil // nobody waits for it
	case len(s.values) >= l.Values:
		return fmt.Errorf("%w: a step sets more than %d values", ErrLimit, l.Values)
	case len(data) > l.Bytes-s.bytes:
		return fmt.Errorf("%w: a step sets more than %d bytes", ErrLimit, l.Bytes)
	}
	s.values = append(s.values, server.Value{Name: name, Data: data})
	s.bytes += len(data)
	return nil
}
