// SPDX-License-Identifier: MIT

package twin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/events"
	"github.com/otfabric/go-ads/server"
	"github.com/otfabric/go-ads/tmc"
)

// Name is the name of the device, which tells that it is none.
const Name = "Simulated PLC"

// DefaultAddr is the address of the device without [Options].Addr.
var DefaultAddr = ams.Addr{NetID: ams.NetID{127, 0, 0, 1, 1, 1}, Port: 851}

var (
	// ErrClosed is the error of a twin after [Twin.Close].
	ErrClosed = errors.New("twin: closed")
	// ErrLimit is more of something than [Limits] allows.
	ErrLimit = errors.New("twin: limit")
	// ErrTask is a task that cannot be added or started.
	ErrTask = errors.New("twin: task")
	// ErrBudget is a step that took longer than [Options].Budget, or than the context of
	// [Twin.Advance] or [Twin.Do].
	ErrBudget = errors.New("twin: the step did not end in time")
	// ErrStopped is a step that was cancelled by [Task.Stop] or [Twin.Close].
	ErrStopped = errors.New("twin: stopped")
	// ErrPanic is a step that panicked, or ended its goroutine.
	ErrPanic = errors.New("twin: the step did not return")
	// ErrScenario is a scenario that is not valid, or does not fit the project.
	ErrScenario = errors.New("twin: scenario")
	// ErrReplaced is a step during which the device got another program: see
	// [Twin.OnlineChange].
	ErrReplaced = errors.New("twin: the program was replaced during the step")
	// ErrFault is a fault that is not valid.
	ErrFault = errors.New("twin: fault")
)

// Options say how a twin is made. The zero value is a device in real time that clients
// cannot write.
type Options struct {
	// Addr is the AMS address; [DefaultAddr] when it is zero.
	Addr ams.Addr
	// Server has options for the server, such as [server.WithRoute]: without one, no
	// client is let in. They come after those of the twin.
	Server []server.Option
	// Writable lets clients write the symbols. The project does not say which are.
	Writable bool
	// Scenario is behaviour without Go code; nil is none.
	Scenario *Scenario
	// Persistent are names and patterns of the symbols that keep their value in
	// [Twin.Restart], as for [adscodec.Types.Find]. The project does not say which are.
	Persistent []string
	// Simulated lets time pass in [Twin.Advance] only.
	Simulated bool
	// Budget is how long a step can take in real time; [DefaultBudget] when it is 0.
	Budget time.Duration
	// Events gets what happens in the twin, one event at a time and in order, on a
	// goroutine of its own. When it is slow, events are left out: see [Twin.EventsDropped].
	Events func(Event)
	Limits Limits
}

// DefaultBudget is the time that a step has. It is there to end a step that hangs.
const DefaultBudget = 10 * time.Second

// Limits bound what a twin takes. A zero field is the default.
type Limits struct {
	StartMemory int // bytes of the start values, see [tmc.File.StartValues]
	Tasks       int // 1000
	Values      int // that one step sets; 100,000
	Bytes       int // of these values together; 64 MiB
	Events      int // that wait for Options.Events; 1024
	Faults      int // 1000
}

func (l Limits) filled() Limits {
	for _, f := range []struct {
		field *int
		usual int
	}{{&l.StartMemory, tmc.DefaultStartMemory}, {&l.Tasks, 1000}, {&l.Values, 100_000}, {&l.Bytes, 64 << 20}, {&l.Events, 1024}, {&l.Faults, 1000}} {
		if *f.field <= 0 {
			*f.field = f.usual
		}
	}
	return l
}

// Event is something that happened in the twin.
type Event struct {
	Time   time.Duration // since the start
	Kind   EventKind
	Task   string   // the name of the task
	Fault  string   // the name of the fault
	Client ams.Addr // to whom the fault happened
	Err    error    // why
}

// EventKind says what happened.
type EventKind int

// The kinds of events.
const (
	// TaskFailed is a step that failed: nothing of it was applied, and the task stopped.
	TaskFailed EventKind = iota + 1
	// FaultHappened is one request that a [Fault] happened to.
	FaultHappened
	// DeviceStopped and DeviceStarted are [Twin.Stop] and [Twin.Start].
	DeviceStopped
	DeviceStarted
	// DeviceRestarted is [Twin.Restart]. Its time is that of the start before.
	DeviceRestarted
	// ProgramChanged is [Twin.OnlineChange].
	ProgramChanged
)

var eventNames = [...]string{"?", "task failed", "fault happened", "device stopped", "device started", "device restarted", "program changed"}

func (k EventKind) String() string {
	if k < 1 || int(k) >= len(eventNames) {
		return fmt.Sprintf("EventKind(%d)", int(k))
	}
	return eventNames[k]
}

// Report says what of a project the twin does not have.
type Report struct {
	// Unused are the start values that were not understood. Zeros are there.
	Unused []tmc.Unused
	// Omitted are the symbols without a size in the file. The device does not have them.
	Omitted []string
	// Incomplete are the types without a layout, see [tmc.File].
	Incomplete []string
	// Misfits are the values of the scenario that do not fit the project since
	// [Twin.OnlineChange], and the names of persistent symbols that it does not have.
	// [New] refuses them.
	Misfits []error
}

// Twin is a simulated device with tasks. Its methods may be called by several goroutines.
type Twin struct {
	srv       *server.Server
	writable  bool
	keeps     []string // names and patterns of persistent symbols
	scenario  *Scenario
	simulated bool
	budget    time.Duration
	limits    Limits
	ctx       context.Context
	cancel    context.CancelFunc
	advancing chan struct{} // holds a token while Advance runs
	events    *deliverer
	faults    faults

	control sync.Mutex     // one Stop, Start, Restart or OnlineChange at a time
	program server.Program // guarded by control, as what a restart begins with

	changing sync.RWMutex // held by a step from the check of epoch until it is applied
	epoch    uint64       // the number of the program

	mu      sync.Mutex
	report  Report
	began   time.Time     // in real time
	now     time.Duration // in simulated time
	past    time.Duration // simulated time before the last restart
	stopped bool
	tasks   []*Task
	names   map[string]bool
	closed  bool
	active  int           // goroutines
	idle    chan struct{} // closed when the twin is, and active is 0
}

// New makes a device from a project, with its start values and the scenario. Nothing
// listens yet: use the functions of [Twin.Server] for that. Close the twin when it is no
// longer needed.
func New(f *tmc.File, o Options) (*Twin, error) {
	if o.Addr == (ams.Addr{}) {
		o.Addr = DefaultAddr
	}
	if o.Budget <= 0 {
		o.Budget = DefaultBudget
	}
	l := o.Limits.filled()
	s, err := server.New(o.Addr, slices.Concat([]server.Option{server.WithInfo(adscodec.DeviceInfo{Name: Name})}, o.Server)...)
	if err != nil {
		return nil, err
	}
	t := &Twin{srv: s, writable: o.Writable, keeps: slices.Clone(o.Persistent), scenario: o.Scenario, simulated: o.Simulated, budget: o.Budget, limits: l, began: time.Now(), names: map[string]bool{}, advancing: make(chan struct{}, 1), idle: make(chan struct{})}
	if o.Scenario != nil {
		t.keeps = append(t.keeps, o.Scenario.doc.Persistent...)
	}
	if err := t.load(f); err != nil {
		return nil, errors.Join(err, s.Close())
	}
	t.ctx, t.cancel = context.WithCancel(context.Background())
	t.events = deliver(o.Events, l.Events)
	if o.Scenario != nil {
		if err := o.Scenario.play(t); err != nil {
			return nil, errors.Join(err, t.Close(context.Background()))
		}
	}
	return t, nil
}

// load gives the server the types, symbols and start values of the project, with those of
// the scenario over them.
func (t *Twin) load(f *tmc.File) error {
	p, r, err := t.read(f)
	if err := errors.Join(append(r.Misfits, err)...); err != nil {
		return err
	}
	r.Misfits = nil
	if _, err := t.srv.OnlineChange(p); err != nil {
		return err
	}
	if t.scenario != nil {
		values, errs := t.scenario.values(device{t.srv}, t.limits)
		err := errors.Join(errs...)
		if err == nil {
			err = t.srv.SetValues(values...)
		}
		if err != nil {
			return err
		}
		p.Values = append(p.Values, values...)
	}
	t.program, t.report = p, r
	return nil
}

// read makes a program of a project.
func (t *Twin) read(f *tmc.File) (server.Program, Report, error) {
	p, r := server.Program{Types: f.Types, Writable: t.writable}, Report{Incomplete: slices.Clone(f.Incomplete)}
	omitted := map[string]bool{}
	for _, m := range f.Modules {
		for _, s := range m.Symbols {
			if s.Size == 0 {
				omitted[s.Name] = true
				r.Omitted = append(r.Omitted, s.Name)
				continue
			}
			p.Symbols = append(p.Symbols, s)
		}
	}
	r.Misfits = persist(p.Symbols, t.keeps)
	starts, unused, err := f.StartValues(t.limits.StartMemory)
	if err != nil {
		return p, r, err
	}
	r.Unused = unused
	for _, v := range starts {
		if !omitted[v.Name] {
			p.Values = append(p.Values, server.Value{Name: v.Name, Data: v.Data})
		}
	}
	return p, r, nil
}

// persist marks the symbols that a pattern finds, and returns an error for each pattern that
// finds none.
func persist(symbols []adscodec.Symbol, patterns []string) (missing []error) {
	if len(patterns) == 0 {
		return nil
	}
	at := make(map[string]int, len(symbols))
	for i, s := range symbols {
		at[s.Name] = i
	}
	for _, p := range patterns {
		found := false
		for v, err := range (*adscodec.Types)(nil).Find(symbols, p) { // without types: no members
			if i, ok := at[v.Name]; ok && err == nil {
				symbols[i].Flags |= adscodec.SymbolFlagPersistent
				found = true
			}
		}
		if !found {
			missing = append(missing, fmt.Errorf("twin: persistent symbol %s: %w", events.Text(p), adscodec.CodeSymbolNotFound))
		}
	}
	return missing
}

// Server returns the device: serve it with [server.Server.Serve] or
// [server.Server.ListenAndServe], and answer methods with [server.Server.HandleMethod].
func (t *Twin) Server() *server.Server { return t.srv }

// Report says what of the project the twin does not have. Look at it before you rely on
// the values.
func (t *Twin) Report() Report {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := t.report
	return Report{slices.Clone(r.Unused), slices.Clone(r.Omitted), slices.Clone(r.Incomplete), slices.Clone(r.Misfits)}
}

// Now returns the time since the start, or since the last [Twin.Restart].
func (t *Twin) Now() time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.nowLocked()
}

func (t *Twin) nowLocked() time.Duration {
	if t.simulated {
		return t.now
	}
	return time.Since(t.began)
}

// EventsDropped returns how many events did not reach [Options].Events.
func (t *Twin) EventsDropped() uint64 { return t.events.dropped() }

// Close stops the tasks and the server, and waits until every goroutine of the twin has
// ended, or ctx has. A step that runs is cancelled, and nothing of it is applied. A step
// or Options.Events must not wait for Close.
func (t *Twin) Close(ctx context.Context) error {
	t.end()
	err := t.srv.Close()
	select {
	case <-t.idle:
	case <-ctx.Done():
		return errors.Join(err, fmt.Errorf("twin: a step still runs: %w", ctx.Err()))
	}
	return errors.Join(err, t.events.close(ctx), t.srv.Wait(ctx))
}

// end stops the tasks, and lets no other begin.
func (t *Twin) end() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.closed = true
	for _, k := range t.tasks {
		k.haltLocked()
	}
	t.cancel()
	if t.active == 0 {
		close(t.idle)
	}
}

// spawnLocked runs fn on a goroutine that Close waits for.
func (t *Twin) spawnLocked(fn func()) {
	t.active++
	go func() {
		defer func() { // also when fn ends the goroutine
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.active--; t.active == 0 && t.closed {
				close(t.idle)
			}
		}()
		fn()
	}()
}

// deliverer calls a function with events, and knows when it has had them all.
type deliverer struct {
	queue *events.Queue[Event]
	stop  sync.Once
	ended chan struct{}

	mu         sync.Mutex
	put, given uint64
	more       chan struct{} // closed with the next event that is given
}

func deliver(fn func(Event), size int) *deliverer {
	if fn == nil {
		return nil
	}
	d := &deliverer{ended: make(chan struct{}), more: make(chan struct{})}
	d.queue = events.New(size, func(e Event) {
		defer func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.given++
			close(d.more)
			d.more = make(chan struct{})
		}()
		fn(e)
	}, func() { close(d.ended) })
	return d
}

func (d *deliverer) add(e Event) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.put++
	d.queue.Put(e)
}

func (d *deliverer) dropped() uint64 {
	if d == nil {
		return 0
	}
	return d.queue.Dropped()
}

// flush waits until each event so far was given to the function or left out.
func (d *deliverer) flush(ctx context.Context) error {
	if d == nil {
		return nil
	}
	until, more := d.had(0)
	for more != nil {
		select {
		case <-more:
		case <-ctx.Done():
			return ctx.Err()
		}
		_, more = d.had(until)
	}
	return nil
}

// had returns how many events there were so far, and what is closed with the next one that
// is given. That is nil when as many as until were given or left out, or all for 0.
func (d *deliverer) had(until uint64) (put uint64, more chan struct{}) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if until == 0 {
		until = d.put
	}
	// A panic is in both, and in given at last.
	if d.given+d.queue.Dropped()-d.queue.Panics() < until {
		more = d.more
	}
	return until, more
}

func (d *deliverer) close(ctx context.Context) error {
	if d == nil {
		return nil
	}
	d.stop.Do(d.queue.Stop)
	select {
	case <-d.ended:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("twin: Options.Events still runs: %w", ctx.Err())
	}
}
