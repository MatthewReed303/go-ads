// SPDX-License-Identifier: MIT

// Package events hands observations to application code through a bounded
// queue, so that a slow, blocked or failing observer cannot stop the protocol.
package events

import (
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

// Queue delivers values to one function, in order, on a goroutine of its own.
type Queue[T any] struct {
	ch      chan T
	stop    chan struct{}
	fn      func(T)
	ended   func()
	dropped atomic.Uint64
	panics  atomic.Uint64

	mu      sync.Mutex
	stopped bool
}

// New starts a queue of size values. ended is called once, after Stop and the
// last call of fn. A panic in fn is dropped with its value.
func New[T any](size int, fn func(T), ended func()) *Queue[T] {
	q := &Queue[T]{ch: make(chan T, size), stop: make(chan struct{}), fn: fn, ended: ended}
	go q.run()
	return q
}

// Put adds v, or drops and counts it when the queue is full or stopped. A nil
// queue ignores it.
func (q *Queue[T]) Put(v T) { q.put(v) }

// put is Put, and reports whether the queue took the value.
func (q *Queue[T]) put(v T) bool {
	if q == nil {
		return false
	}
	q.mu.Lock() // a value put before Stop is seen by run after it
	defer q.mu.Unlock()
	if q.stopped {
		q.dropped.Add(1)
		return false
	}
	select {
	case q.ch <- v:
		return true
	default:
		q.dropped.Add(1)
		return false
	}
}

// Panics returns how often fn panicked or ended its goroutine. Each of them is
// in Dropped too.
func (q *Queue[T]) Panics() uint64 {
	if q == nil {
		return 0
	}
	return q.panics.Load()
}

// Dropped returns the number of values that were not delivered.
func (q *Queue[T]) Dropped() uint64 {
	if q == nil {
		return 0
	}
	return q.dropped.Load()
}

// Stop ends the queue after the values it holds. It does not wait. Call it
// once.
func (q *Queue[T]) Stop() {
	if q != nil {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.stopped = true
		close(q.stop)
	}
}

func (q *Queue[T]) run() {
	finished := false
	defer func() {
		if finished {
			q.ended()
		} else { // fn ended the goroutine with runtime.Goexit
			q.dropped.Add(1)
			q.panics.Add(1)
			go q.run()
		}
	}()
	for {
		select {
		case v := <-q.ch:
			q.call(v)
		case <-q.stop:
			for {
				select {
				case v := <-q.ch:
					q.call(v)
				default:
					finished = true
					return
				}
			}
		}
	}
}

func (q *Queue[T]) call(v T) {
	defer func() {
		if recover() != nil {
			q.dropped.Add(1)
			q.panics.Add(1)
		}
	}()
	q.fn(v)
}

// Source returns the source that an address belongs to, for whoever counts by where
// something comes from: an IPv4 address itself, or the 64 bits in front of an IPv6 address,
// as one host has all the addresses behind those.
func Source(a netip.Addr) netip.Addr {
	if a = a.Unmap().WithZone(""); a.Is6() {
		p, _ := a.Prefix(64) // of a valid address: it has no error
		return p.Addr()
	}
	return a
}

// Limiter lets one event of a kind through each second. It is not safe for
// concurrent use.
type Limiter[K comparable] struct {
	last       map[K]time.Time
	suppressed map[K]uint64
}

// Allow reports whether an event of kind k at now may pass, and how many did
// not since the last one that did.
func (l *Limiter[K]) Allow(k K, now time.Time) (bool, uint64) {
	if l.last == nil {
		l.last, l.suppressed = map[K]time.Time{}, map[K]uint64{}
	}
	if t, ok := l.last[k]; ok && now.Sub(t) < time.Second {
		l.suppressed[k]++
		return false, 0
	}
	n := l.suppressed[k]
	l.last[k], l.suppressed[k] = now, 0
	return true, n
}

// Shared is a queue whose room is divided among classes of values: a flood of
// one class takes the room of that class and no other. The values are still
// delivered in the order in which they came, by one goroutine.
type Shared[T any] struct {
	q       *Queue[classed[T]]
	room    []int32
	used    []atomic.Int32
	dropped []atomic.Uint64
}

type classed[T any] struct {
	class int
	v     T
}

// NewShared starts a queue with room[i] values for class i. See [New] for fn
// and ended.
func NewShared[T any](room []int, fn func(T), ended func()) *Shared[T] {
	s := &Shared[T]{used: make([]atomic.Int32, len(room)), dropped: make([]atomic.Uint64, len(room))}
	size := 0
	for _, n := range room {
		s.room = append(s.room, int32(min(max(n, 0), 1<<30)))
		size += int(s.room[len(s.room)-1])
	}
	s.q = New(size, func(c classed[T]) {
		s.used[c.class].Add(-1) // before fn: it may not return
		fn(c.v)
	}, ended)
	return s
}

// Put adds v to the room of its class, or drops and counts it for that class
// when the room is taken or the queue stopped. A nil queue ignores it.
func (s *Shared[T]) Put(class int, v T) { s.Offer(class, v) }

// Offer is Put, and reports whether the queue took the value: fn is called
// with it then, unless fn does not return from a value before it.
func (s *Shared[T]) Offer(class int, v T) bool {
	if s == nil {
		return false
	}
	if s.used[class].Add(1) > s.room[class] {
		s.used[class].Add(-1)
		s.dropped[class].Add(1)
		return false
	}
	if !s.q.put(classed[T]{class, v}) { // stopped: the channel has the room of all classes
		s.used[class].Add(-1)
		s.dropped[class].Add(1)
		return false
	}
	return true
}

// Dropped returns the number of values of a class that were not taken. Those
// that fn lost by a panic are in Panics.
func (s *Shared[T]) Dropped(class int) uint64 {
	if s == nil {
		return 0
	}
	return s.dropped[class].Load()
}

// Panics is that of [Queue].
func (s *Shared[T]) Panics() uint64 {
	if s == nil {
		return 0
	}
	return s.q.Panics()
}

// Stop is that of [Queue].
func (s *Shared[T]) Stop() {
	if s != nil {
		s.q.Stop()
	}
}

// Window lets a number of events through in each second. It is not safe for
// concurrent use.
type Window struct {
	Most       int
	start      time.Time
	passed     int
	suppressed uint64
}

// Allow reports whether an event at now may pass, and how many did not since
// the last one that did.
func (w *Window) Allow(now time.Time) (bool, uint64) {
	if d := now.Sub(w.start); d >= time.Second || d < 0 {
		w.start, w.passed = now, 0
	}
	if w.passed >= w.Most {
		w.suppressed++
		return false, 0
	}
	w.passed++
	n := w.suppressed
	w.suppressed = 0
	return true, n
}

// Left returns how many events did not pass since the last one that did, and
// forgets them: for the one who says so in another way than with the next
// event.
func (w *Window) Left() uint64 {
	n := w.suppressed
	w.suppressed = 0
	return n
}

// Fair is a [Window] that also lets the first event of a source through when others have
// used the second up, until Most sources had an event in it: so fewer than twice Most
// events pass in a second. It is not safe for concurrent use.
type Fair struct {
	Window
	told map[netip.Addr]struct{} // the sources with an event in this second; Most at most
}

// Allow is that of [Window], for an event of a source: see [Source].
func (f *Fair) Allow(from netip.Addr, now time.Time) (bool, uint64) {
	before := f.start
	ok, n := f.Window.Allow(now)
	if f.told == nil || f.start != before {
		f.told = map[netip.Addr]struct{}{}
	}
	if _, known := f.told[from]; !ok && !known && len(f.told) < f.Most {
		ok, n = true, f.Left()-1 // it is no longer one of those that did not pass
	}
	if ok {
		f.told[from] = struct{}{}
	}
	return ok, n
}

// MaxText is how many bytes [Text] returns at most.
const MaxText = 256

// Text makes a text fit to be kept and shown: the text of an error can quote
// what a peer sent, and be as long as the peer likes. What it returns has no
// control character, nothing that changes the direction of text and no bytes
// that are no UTF-8, but their escapes, and MaxText bytes at most.
func Text(s string) string {
	plain := len(s) <= MaxText
	for _, r := range s {
		plain = plain && r != utf8.RuneError && unicode.IsPrint(r)
	}
	if plain {
		return s
	}
	var b strings.Builder
	b.Grow(MaxText) // and no more: the text is kept
	for i, r := range s {
		if b.Len() > MaxText-len("\\U0010ffff")-len("…") {
			b.WriteString("…")
			break
		}
		switch {
		case r == utf8.RuneError:
			_, size := utf8.DecodeRuneInString(s[i:])
			if size != 1 { // the character itself, and no broken byte
				b.WriteString(`\ufffd`)
				continue
			}
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r < 0x10000:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	return b.String()
}
