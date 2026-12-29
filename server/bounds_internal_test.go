// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"fmt"
	"net/netip"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/secure"
)

// The tests here measure each bound of LIMITATIONS.md three ways, and each way has its
// own number there and its own check here:
//
//   - the most memory that is kept at one time, as the heap has it after a collection
//     at the moment when most is kept;
//   - all that is allocated on the way, as the count of the runtime has it;
//   - the work, as a number of steps that the test counts, with the time that it took on
//     the machine of the test in the log, which no check is about.
//
// The numbers in the comments are of 64 bits. They also have the inputs at each limit and
// one over it.

// live returns the bytes of the heap after a collection.
func live() uint64 {
	var m runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// allocated returns what fn allocates: the least of some runs, as another goroutine of
// the tests can allocate meanwhile. The time is that of the run with the least.
func allocated(fn func()) (bytes uint64, wall time.Duration) {
	bytes = ^uint64(0)
	for range 5 {
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		start := time.Now()
		fn()
		took := time.Since(start)
		runtime.ReadMemStats(&b)
		if n := b.TotalAlloc - a.TotalAlloc; n < bytes {
			bytes, wall = n, took
		}
	}
	return bytes, wall
}

// more returns how much more the heap keeps at a moment than before.
func more(before uint64) uint64 {
	if now := live(); now > before {
		return now - before
	}
	return 0
}

// The costliest name, and a sum of 500 of them: the three measures of looking them up.
func TestBoundsOfNames(t *testing.T) {
	const perName, perSum, items = 4 * maxMemberName, 500 * 4 * maxMemberName, 500
	member := "m" + strings.Repeat("x", 60)
	s, path := nest(t, "Main.s", member, false, true)
	worst := strings.ToUpper("Main.s" + path + ".v") // in capitals: each piece is made again in small letters
	steps := strings.Count(path, ".") + 1
	if _, found := s.table.find(worst); !found || len(worst) < maxMemberName*9/10 {
		t.Fatalf("the name of %d bytes is not found", len(worst))
	}
	// The work: one look at the index for each piece of the name at most, and one step for
	// each member, element and pointer behind the symbol, 64 at most.
	_, _, _, looks := s.table.names.longest(worst, ".[^", true)
	if pieces := strings.Count(worst, ".") + 1; looks > pieces || looks > maxMemberName || steps != maxSteps {
		t.Errorf("%d looks for %d pieces, and %d steps", looks, pieces, steps)
	}
	// All that one lookup allocates. What is kept of it is the entry with its name: that is
	// measured below for 500, as one is less than the heap can tell.
	cumulative, wall := allocated(func() { s.table.find(worst) })
	t.Logf("one name of %d bytes and %d steps: %d bytes allocated, %d looks, %v", len(worst), steps, cumulative, looks, wall)
	// Measured: 8192 bytes allocated.
	if cumulative > perName {
		t.Errorf("one name: %d bytes allocated, want at most %d", cumulative, perName)
	}
	// A sum of 500: all that the lookups allocate, and the most that is kept at a time
	// when who asked keeps every entry until the last, as the answer of a sum does.
	cumulative, wall = allocated(func() {
		for range items {
			s.table.find(worst)
		}
	})
	before := live()
	entries, peak := make([]entry, 0, items), uint64(0)
	for i := range items {
		e, _ := s.table.find(worst)
		if entries = append(entries, e); i%50 == 49 {
			peak = max(peak, more(before))
		}
	}
	runtime.KeepAlive(entries)
	t.Logf("500 such names: %d bytes allocated, %d kept at most, %d looks and %d steps, %v", cumulative, peak, items*looks, items*steps, wall)
	// Measured: 4,096,000 bytes allocated; 2,121,744 kept at most, 4243 for a name: 500
	// entries with their names.
	if most := uint64(items * (maxMemberName + 512)); cumulative > perSum || peak > most || peak == 0 {
		t.Errorf("500 names: %d bytes allocated and %d kept at most, want at most %d and %d", cumulative, peak, perSum, most)
	}
}

// The inputs at each limit of a name and one over it.
func TestLimitsOfNamesAtAndOver(t *testing.T) {
	s := chain(t, 3, 7)
	round := strings.Repeat(".next^", maxPointers)
	deep := ".deep" + strings.Repeat("."+inName, maxSteps-2*maxPointers-1)
	in, _ := nest(t, "Main.s", "m", false, false)
	long := func(n int) string { return "Main." + strings.Repeat("x", n-5) }
	for what, x := range map[string]struct {
		s     *Server
		name  string
		found bool
	}{
		"16 pointers":                     {s, "Main.n" + round + ".v", true},
		"17 pointers":                     {s, "Main.n" + round + ".next^.v", false},
		"64 steps, 16 of them pointers":   {s, "Main.n" + round + deep, true},
		"65 steps":                        {s, "Main.n" + round + deep + "." + inName, false},
		"63 members and the last":         {in, "Main.s" + strings.Repeat(".m", 63) + ".v", true},
		"a member behind the last":        {in, "Main.s" + strings.Repeat(".m", 63) + ".v.v", false},
		"a name of 4096 bytes":            {in, "Main.s" + strings.Repeat(".m", 63) + ".v" + strings.Repeat(" ", 0), true},
		"a name of 4097 bytes, not found": {in, long(maxMemberName + 1), false},
	} {
		if _, found := x.s.table.find(x.name); found != x.found {
			t.Errorf("%s: found %t", what, found)
		}
	}
	// A symbol with the longest name that a table takes is found by it, in a request for a
	// part of it only up to 4096 bytes; a name of one byte more is refused by the table.
	for n, want := range map[int]bool{maxMemberName - 2: true, maxMemberName: true, MaxNameLength: true, MaxNameLength + 1: false} {
		d, err := New(ams.Addr{})
		if err != nil {
			t.Fatal(err)
		}
		err = d.AddSymbol(Symbol{Name: long(n), Type: "INT"})
		if (err == nil) != want {
			t.Errorf("a symbol with a name of %d bytes: %v", n, err)
		}
		if _, found := d.table.find(long(n)); found != want {
			t.Errorf("a symbol with a name of %d bytes: found %t", n, found)
		}
		if _, found := d.table.find(long(n) + ".x"); found {
			t.Errorf("a part of an INT with a name of %d bytes is found", n)
		}
	}
}

// The index of the names: what building it allocates for a piece, beside what it keeps
// (TestNameIndexMemory), and the looks of a lookup.
func TestBoundsOfNameIndex(t *testing.T) {
	const pieces = 30_000
	deep := "a" + strings.Repeat(".a", pieces-1)
	shapes := map[string][]string{"one name of 30,000 pieces": {deep}}
	for _, fan := range []int{2, 3, fewNames, fewNames + 1, 64} {
		var all []string
		for i := range pieces / 2 / fan {
			for j := range fan {
				all = append(all, fmt.Sprintf("main.v%05d.w%02d", i, j))
			}
		}
		shapes[fmt.Sprint(fan, " behind each of many pieces")] = all
	}
	for shape, all := range shapes {
		count := 0
		for _, name := range all {
			count += strings.Count(name, ".") + 1
		}
		var n *names
		cumulative, wall := allocated(func() {
			n = new(names)
			add(n, all)
		})
		looks := 0
		for _, name := range all {
			at, end, found, probes := n.longest(name, "", true)
			if looks += probes; !found || end != len(name) || all[at] != name || probes != strings.Count(name, ".")+1 {
				t.Fatalf("%s: %.20q is found %t with %d looks", shape, name, found, probes)
			}
		}
		t.Logf("%s: %d bytes allocated for each of about %d pieces, %d looks for %d names, built in %v", shape, cumulative/uint64(count), count, looks, len(all), wall)
		// Measured: 48 bytes for a piece of the one long name, and 48 to 72 for the others,
		// where a list grows by one piece at a time and a map by doubling.
		if per := cumulative / uint64(count); per > 128 {
			t.Errorf("%s: %d bytes allocated for each piece, want at most 128", shape, per)
		}
	}
}

// The queue of events with every place taken and as many sources as the server knows:
// what it keeps, what an event allocates that has no place, and how far the server looks
// for a place.
func TestBoundsOfEvents(t *testing.T) {
	gate := make(chan struct{})
	defer close(gate)
	before := live()
	s := newTest(t, WithEvents(func(Event) { <-gate }))
	h := s.host
	// Made once: what an event allocates is the server's. It has no character that is
	// written as an escape, which allocates more under the race detector only.
	text := strings.Repeat("é", 1<<11)
	long := func() string { return text }
	address := func(i int) netip.AddrPort {
		return netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 2, byte(i >> 8), byte(i)}), 1)
	}
	event := func(kind EventKind, source int) Event {
		return Event{Kind: kind, Remote: address(source), Reason: long(),
			Secure: secure.Connection{Hostname: long(), Name: long(), CommonName: long(), SerialNumber: long()}}
	}
	h.offer(event(ConnectionAccepted, 0), nil) // the function has this one, and does not return
	for class, kind := range map[int]EventKind{classChange: ChangeDone, classRefused: ConnectionRefused, classRequest: RequestRefused} {
		// At the limit, and one over it.
		for i := range eventRoom[class] {
			if h.offer(event(kind, i), nil); h.events.Dropped(class) != 0 {
				t.Fatalf("class %d: event %d of %d has no place", class, i+1, eventRoom[class])
			}
		}
		if h.offer(event(kind, 0), nil); h.events.Dropped(class) != 1 {
			t.Errorf("class %d: one event over the room is not dropped", class)
		}
	}
	// One source has 48 places, and its next event is counted. With eight sources the 384
	// places are taken; the event of a ninth has the place of one of theirs.
	for i := range sourceRoom + 1 {
		h.offer(event(ConnectionAccepted, 1), nil)
		if st := s.Stats(); st.SourceEventsUnlisted != uint64(i/sourceRoom) {
			t.Fatalf("event %d of one source: %d without a place", i+1, st.SourceEventsUnlisted)
		}
	}
	for source := 2; source <= 8; source++ {
		for range sourceRoom {
			h.offer(event(ConnectionAccepted, source), nil)
		}
	}
	waits := func() (events, sources int) {
		h.sourceMu.Lock()
		defer h.sourceMu.Unlock()
		return h.line.Len(), len(h.sources)
	}
	if events, sources := waits(); events != eventRoom[classSecurity] || sources != 8 || s.Stats().SourceEventsUnlisted != 1 {
		t.Fatalf("%d events of %d sources wait", events, sources)
	}
	if h.offer(event(ConnectionAccepted, 9), nil); s.Stats().SourceEventsUnlisted != 2 || s.Stats().SecurityEventsDropped != 0 {
		t.Errorf("the event of a ninth source: %+v", s.Stats())
	}
	// A flood of more sources than the server knows: it knows 1024, looks at no more for
	// a place, and keeps 384 events.
	const flood, runs = 6000, 5
	h.sourceMu.Lock()
	h.looked = 0
	h.sourceMu.Unlock()
	cumulative, wall := allocated(func() { // it runs this five times
		for i := range flood {
			h.offer(event(ConnectionAccepted, 10+i%4096), nil)
		}
	})
	events, sources := waits()
	h.sourceMu.Lock()
	looked := h.looked
	h.sourceMu.Unlock()
	kept := more(before)
	runtime.KeepAlive(s)
	t.Logf("%d events of %d sources wait: %d bytes kept; an event without a place allocates %d bytes and takes %v; %d sources looked at for %d events", events, sources, kept, cumulative/flood, wall/flood, looked, runs*flood)
	// Measured: 2,131,360 bytes kept with every text of every event at its limit; 1440
	// bytes allocated for an event without a place, the five texts that are cut to 256
	// bytes. The server looks at the sources for an event only when one of them can make
	// room, at 1024 then: here for the first event of each source that it comes to know.
	const keeps, allocates = 5 << 19, 2048
	if events != eventRoom[classSecurity] || sources != maxSources || kept > keeps || cumulative/flood > allocates || looked > runs*flood*maxSources || looked > 2*maxSources*maxSources {
		t.Errorf("%d events of %d sources wait, %d bytes kept, %d allocated for an event, %d sources looked at", events, sources, kept, cumulative/flood, looked)
	}
}

// A sum of 500 items with an authorizer: one question for each item, what they allocate
// together and what is kept while the last one is asked. A sum of 501 is not asked about.
func TestBoundsOfDecisions(t *testing.T) {
	var calls atomic.Int64
	var peak atomic.Uint64
	var before uint64
	s := newTest(t, WithAuthorizer(func(_ context.Context, q AccessRequest) error {
		if n := calls.Add(1); n%500 == 0 && before != 0 {
			peak.Store(max(peak.Load(), more(before)))
		}
		return nil
	}))
	sum := func(items int) []byte {
		data := make([]byte, 0, 12*items)
		for range items {
			data = append(append(data, 0x40, 0x40, 0, 0, 0, 0, 0, 0), 2, 0, 0, 0)
		}
		body, err := adscodec.ReadWriteRequest{Group: adscodec.GroupSumRead, Offset: uint32(items), ReadLength: uint32(6 * items), Data: data}.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	l := &link{h: s.host, frame: s.cfg.limits.FrameData, ctx: t.Context(), remote: netip.MustParseAddrPort("192.0.2.9:1")}
	c := newConn(l, s, ams.Addr{})
	head := ams.Header{Target: s.addr, Command: adscodec.CmdReadWrite}
	decide := func(items int) ruling {
		return l.rule(c.questions(head, sum(items)), func(int, adscodec.ReturnCode) bool { return true })
	}
	for items, want := range map[int]int64{1: 1, 499: 499, 500: 500, 501: 0} {
		calls.Store(0)
		r := decide(items)
		if calls.Load() != want || (r.code == adscodec.CodeOK) != (want > 0) || want > 0 && len(r.items) != items {
			t.Errorf("a sum of %d items: %d questions, code %v", items, calls.Load(), r.code)
		}
	}
	body := sum(500)
	cumulative, wall := allocated(func() { l.rule(c.questions(head, body), nil) })
	// What the runtime frees of something else meanwhile can hide it: then it is looked at again.
	for try := 0; try < 10 && peak.Load() == 0; try++ {
		before = live()
		l.rule(c.questions(head, body), nil)
	}
	t.Logf("a sum of 500 items: %d bytes allocated, %d kept while the last is asked, 500 questions, %v", cumulative, peak.Load(), wall)
	// Measured: 217,280 bytes allocated, 139,360 kept at most: the 500 questions.
	if cumulative > 256<<10 || peak.Load() > 256<<10 || peak.Load() == 0 {
		t.Errorf("a sum of 500 items: %d bytes allocated and %d kept at most, want at most %d each", cumulative, peak.Load(), 256<<10)
	}
	// The goroutine that asked gives its place back after it has said what the answer is.
	for end := time.Now().Add(30 * time.Second); s.DecisionAddresses() != 0 || len(s.deciding) != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("a place for a decision is still taken")
		}
	}
}
