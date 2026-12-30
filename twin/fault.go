// SPDX-License-Identifier: MIT

package twin

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/events"
	"github.com/otfabric/go-ads/server"
)

// Fault is something that goes wrong with the requests of clients, as in a plant. Every
// field that is set makes it one for fewer requests: the zero value of all but Name and Kind
// is a fault of the whole device, from now on. [Twin.Stop], [Twin.Restart] and
// [Twin.OnlineChange] are what happens to the device itself.
type Fault struct {
	// Name is for [Twin.EndFault] and for events.
	Name string
	// Kind says what happens. [server.FaultSilence] of the whole device, without Operations,
	// Source, After and Times, holds back the samples of subscriptions too.
	Kind server.FaultKind
	// Code is the answer for [server.FaultRefuse].
	Code adscodec.ReturnCode
	// Delay is that of [server.FaultDelay]. It passes in real time, also in a twin with
	// simulated time: the client has a real clock.
	Delay time.Duration
	// Symbols are names and patterns as for [server.Server.Select]; none is any request. One
	// that finds nothing is an error now, and matches nothing after an online change took
	// its symbol away.
	Symbols    []string
	Operations []server.Operation // none is any
	Source     ams.Addr           // the zero value is any client
	// From and Until are times of [Twin.Now]; the zero value of Until is no end. They come
	// again after a [Twin.Restart].
	From, Until time.Duration
	// After is how many requests in the scope a client sends before the fault, and Times to
	// how many it happens then; 0 is all. They are counted for each client by its AMS
	// address, and go on when it connects again. The clients after the first 10,000 are
	// counted as one.
	After, Times int
}

// faults are those of a twin, in the order in which they were set.
type faults struct {
	mu   sync.Mutex
	list []*active
}

type active struct {
	Fault
	with   server.Fault
	counts map[ams.Addr]int
	hits   uint64
}

const maxCounted = 10_000

// SetFault begins a fault, or replaces the one with its name and counts from the start.
// Of several faults for a request, the one that was set first happens. Each time is an
// [Event].
func (t *Twin) SetFault(f Fault) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w %q: %s", ErrFault, events.Text(f.Name), fmt.Sprintf(format, args...))
	}
	switch {
	case f.Name == "":
		return bad("it needs a name")
	case f.Kind < server.FaultRefuse || f.Kind > server.FaultCutAnswer:
		return bad("there is no kind %d", int(f.Kind))
	case (f.Kind == server.FaultRefuse) != (f.Code != adscodec.CodeOK):
		return bad("a code is for a request that is refused, and only for that")
	case (f.Kind == server.FaultDelay) != (f.Delay != 0) || f.Delay < 0 || f.Delay > maxTime:
		return bad("a delay is for an answer that comes late, and only for that")
	case f.From < 0 || f.Until < 0 || f.Until != 0 && f.Until <= f.From:
		return bad("it ends before it begins")
	case f.After < 0 || f.Times < 0:
		return bad("it is counted in negative numbers")
	}
	f.Symbols, f.Operations = slices.Clone(f.Symbols), slices.Clone(f.Operations)
	a := &active{Fault: f, with: server.Fault{Kind: f.Kind, Code: f.Code, Delay: f.Delay, Scope: server.Scope{Operations: f.Operations, Source: f.Source}}, counts: map[ams.Addr]int{}}
	if len(f.Symbols) > 0 {
		s, err := t.srv.Select(f.Symbols...)
		if err != nil {
			return fmt.Errorf("%w %q: %w", ErrFault, events.Text(f.Name), err)
		}
		a.with.Symbols = s
	}
	if !t.faults.set(a, t.limits.Faults) {
		return fmt.Errorf("%w: more than %d faults", ErrLimit, t.limits.Faults)
	}
	t.srv.SetFaults(t.happens)
	t.srv.HoldSamples(t.silent)
	return nil
}

func (f *faults) set(a *active, limit int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i := f.at(a.Name); i >= 0 {
		f.list[i] = a
	} else if len(f.list) >= limit {
		return false
	} else {
		f.list = append(f.list, a)
	}
	return true
}

func (f *faults) at(name string) int {
	return slices.IndexFunc(f.list, func(a *active) bool { return a.Name == name })
}

// EndFault ends a fault, and returns how often it happened. ok is false when there is none
// with that name. An answer that is late already stays late.
func (t *Twin) EndFault(name string) (times uint64, ok bool) {
	f := &t.faults
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.at(name)
	if i < 0 {
		return 0, false
	}
	times = f.list[i].hits
	f.list = slices.Delete(f.list, i, i+1)
	return times, true
}

// FaultCount returns how often a fault happened, or 0 when there is none with that name.
func (t *Twin) FaultCount(name string) uint64 {
	f := &t.faults
	f.mu.Lock()
	defer f.mu.Unlock()
	if i := f.at(name); i >= 0 {
		return f.list[i].hits
	}
	return 0
}

func (a *active) during(now time.Duration) bool {
	return now >= a.From && (a.Until == 0 || now < a.Until)
}

// happens tells the server which fault happens to a request.
func (t *Twin) happens(r server.FaultRequest) (server.Fault, bool) {
	now := t.Now()
	a := t.faults.next(r, now)
	if a == nil {
		return server.Fault{}, false
	}
	t.events.add(Event{Time: now, Kind: FaultHappened, Fault: a.Name, Client: r.Source})
	return a.with, true
}

func (f *faults) next(r server.FaultRequest, now time.Duration) *active {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.list {
		if !a.during(now) || !r.In(a.with.Scope) {
			continue
		}
		if a.After > 0 || a.Times > 0 {
			who := r.Source
			if _, known := a.counts[who]; !known && len(a.counts) >= maxCounted {
				who = ams.Addr{}
			}
			n := a.counts[who]
			if a.Times > 0 && n-a.After >= a.Times {
				continue
			}
			a.counts[who] = n + 1
			if n < a.After {
				continue
			}
		}
		a.hits++
		return a
	}
	return nil
}

// silent tells the server whether it sends samples.
func (t *Twin) silent() bool {
	now := t.Now()
	f := &t.faults
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.list, func(a *active) bool {
		return a.Kind == server.FaultSilence && a.during(now) && len(a.Symbols)+len(a.Operations)+a.After+a.Times == 0 && a.Source == ams.Addr{}
	})
}
