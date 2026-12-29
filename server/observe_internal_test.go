// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/transport"
	"github.com/otfabric/go-ads/secure"
)

// Every way in which a connection ends or is refused has a cause of its own.
func TestCauseOf(t *testing.T) {
	for want, err := range map[Cause]error{
		CauseNone:          nil,
		CauseClosed:        fmt.Errorf("x: %w", ErrClosed),
		CauseFirstFrame:    errFirstFrame,
		CauseNoRoute:       errNoRoute,
		CauseRouteLimit:    errRouteLimit,
		CauseLogin:         fmt.Errorf("%w: %w", secure.ErrRefused, secure.RefusedLogin),
		CauseCertificate:   fmt.Errorf("%w: %w", secure.ErrRefused, secure.RefusedCertificate),
		CauseHandshake:     secure.ErrNoCommonTLS,
		CauseMalformed:     transport.ErrFraming,
		CauseTransport:     errors.New("reset"),
		CauseForeignSource: caused{CauseForeignSource, errors.New("x")},
	} {
		if got := causeOf(err); got != want {
			t.Errorf("%v: %v, want %v", err, got, want)
		}
	}
	if causeOf(fmt.Errorf("%w: %w", secure.ErrRefused, secure.RefusedName)) != CauseCertificate || causeOf(secure.ErrUntrusted) != CauseCertificate || causeOf(secure.ErrMalformed) != CauseHandshake {
		t.Error("the causes of a handshake")
	}
	if err := (caused{CauseNoRoute, errNoRoute}); err.Error() != errNoRoute.Error() || !errors.Is(err, errNoRoute) {
		t.Error(err)
	}
}

// After Close nothing of the application is started any more.
func TestNoCallsAfterClose(t *testing.T) {
	calls := 0
	s := newTest(t, WithAuthorizer(func(context.Context, AccessRequest) error { calls++; return nil }))
	l := &link{h: s.host, ctx: t.Context()}
	one := questions{asked: []AccessRequest{{}}}
	if r := l.rule(one, nil); r.code != adscodec.CodeOK || !r.asked {
		t.Fatal(r.code)
	}
	_ = s.Close()
	if r := l.rule(one, nil); r.code != adscodec.CodeAccessDenied || calls != 1 {
		t.Error(r.code, calls)
	}
	if s.goApplication(nil, func() { calls++ }) {
		t.Error("it began")
	}
	<-s.Done()
	if st := s.Stats(); calls != 1 || st.Unauthorized != 1 || st.AuthorizerFailed != 1 || st.Authorizers != 0 {
		t.Errorf("%d calls, %+v", calls, st)
	}
}

// A device that left its router gives no handles to the connections that it had.
func TestHandleOfDeviceThatLeft(t *testing.T) {
	s := newTest(t)
	c := newConn(&link{h: s.host, frame: s.cfg.limits.FrameData, ctx: t.Context()}, s, ams.Addr{})
	c.handles = nil
	out, done := c.readWriteOwn(adscodec.ReadWriteRequest{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("x\x00")})
	if !done || out.code != adscodec.CodeNoMoreHandles || s.Stats().LimitsReached != 0 {
		t.Errorf("%+v, %t", out, done)
	}
}

// A request that cannot be read, and one that nothing can be asked about, is refused
// without a question, whatever it is for.
func TestRuleOfUnreadable(t *testing.T) {
	calls := 0
	s := newTest(t, WithAuthorizer(func(context.Context, AccessRequest) error { calls++; return nil }))
	l := &link{h: s.host, ctx: t.Context()}
	h := ams.Header{Target: ams.Addr{Port: 851}, Command: adscodec.CmdRead, InvokeID: 4}
	for want, err := range map[adscodec.ReturnCode]error{
		adscodec.CodeInvalidSize: adscodec.ErrMalformed, adscodec.CodeServiceNotSupported: errCommand, adscodec.CodeAccessDenied: errInside,
	} {
		if r := l.rule(questionsApart(h, nil, err, 3), nil); r.code != want || r.asked {
			t.Errorf("%v: %+v", err, r)
		}
	}
	if qs := questionsApart(h, nil, errSumItems, 3); qs.code != adscodec.CodeInvalidSize || qs.malformed {
		t.Errorf("%+v", qs)
	}
	if r := l.rule(questionsApart(h, nil, nil, 3), nil); r.code != adscodec.CodeInvalidSize {
		t.Errorf("nothing taken apart: %+v", r)
	}
	if r := l.rule(questions{}, nil); r.code != adscodec.CodeAccessDenied || r.asked || calls != 0 {
		t.Errorf("no question: %+v, %d calls", r, calls)
	}
}

// A panic on the goroutine that sends the samples ends its connection, and is counted.
func TestNotifierPanics(t *testing.T) {
	r, l, _ := testRouter(t)
	c := newConn(l, newTest(t), ams.Addr{})
	c.subs[1] = &subscription{conn: c, handle: 1, started: true, own: func() []byte { panic("a value") }}
	c.notify()
	if st := r.Stats(); st.Panics != 1 || l.ctx.Err() == nil {
		t.Errorf("%+v, %v", st, l.ctx.Err())
	}
}

// A sum whose items were not all decided has none that is carried out.
func TestVerdictOfUndecidedItems(t *testing.T) {
	s := newTest(t, WithAuthorizer(func(context.Context, AccessRequest) error { return nil }))
	c := newConn(&link{h: s.host, ctx: t.Context()}, s, ams.Addr{})
	ok, no := adscodec.CodeOK, adscodec.CodeAccessDenied
	if c.verdict(nil, 0, 2) != no || c.verdict([]adscodec.ReturnCode{ok}, 0, 2) != no || c.verdict([]adscodec.ReturnCode{ok, no}, 0, 2) != ok || c.verdict([]adscodec.ReturnCode{ok, no}, 1, 2) != no {
		t.Error("with an authorizer")
	}
	if c := newConn(&link{h: newTest(t).host, ctx: t.Context()}, s, ams.Addr{}); c.verdict(nil, 0, 2) != ok {
		t.Error("without one")
	}
}

// An event that the queue does not take, of a source that has others in it, is told with
// the last of those: its number is not lost with it.
func TestEventNotTakenIsToldLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var got []Event
		gate := make(chan struct{})
		s, err := New(ams.Addr{Port: 851}, WithEvents(func(e Event) {
			<-gate
			mu.Lock()
			defer mu.Unlock()
			got = append(got, e)
		}))
		if err != nil {
			t.Fatal(err)
		}
		h := s.host
		from := netip.MustParseAddrPort("192.0.2.50:1")
		for range 3 {
			h.event(Event{Kind: ConnectionAccepted, Remote: from})
		}
		synctest.Wait() // the function has the first one, and two wait
		_ = s.Close()   // the queue takes nothing more, and gives what it has
		synctest.Wait()
		h.event(Event{Kind: ConnectionClosed, Remote: from, Suppressed: 4})
		h.event(Event{Kind: ConnectionClosed, Remote: netip.MustParseAddrPort("192.0.2.51:1")}) // of a source with nothing in the queue
		close(gate)
		<-s.Done()
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		told := map[netip.Addr]uint64{}
		for _, e := range got {
			if e.Kind == LimitReached && e.Cause == CauseEventLimit {
				told[e.Remote.Addr()] += e.Suppressed
			}
		}
		// The event and the four that it stood for; and the one of the other source, which
		// is told with no address.
		if len(got) != 5 || told[from.Addr()] != 5 || told[netip.Addr{}] != 1 || h.events.Dropped(classSecurity) != 2 {
			t.Errorf("%d events, told of %v, %d dropped", len(got), told, h.events.Dropped(classSecurity))
		}
	})
}

// Whatever many goroutines offer while the function of the application is slow, stops
// and goes on, and while the server closes: each event is delivered or told of in the
// number of another, once. For a source, what was delivered and told with its address
// is never more than what it had, and the rest is told without an address or still kept.
func TestEveryEventIsToldOnce(t *testing.T) {
	type count struct{ delivered, told uint64 }
	var mu sync.Mutex
	got, noAddress, hold := map[netip.Addr]*count{}, uint64(0), make(chan struct{}, 1)
	s, err := New(ams.Addr{Port: 851}, WithEvents(func(e Event) {
		hold <- struct{}{} // a place that the test takes away at times
		<-hold
		mu.Lock()
		defer mu.Unlock()
		source := e.Remote.Addr()
		c := got[source]
		if c == nil {
			c = new(count)
			got[source] = c
		}
		switch {
		case e.Kind != LimitReached:
			c.delivered++
			c.told += e.Suppressed
		case source.IsValid():
			c.told += e.Suppressed
		default:
			noAddress += e.Suppressed
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	h := s.host
	const sources, each = 13, 3000 // more sources than have room together: 8 times 48 places
	offered := make([]uint64, sources)
	address := func(i int) netip.AddrPort {
		if i == 0 {
			return netip.AddrPort{} // programs and peers without one
		}
		return netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, 0, byte(i)}), uint16(i))
	}
	offer := func(i, part, from, to int) {
		n := uint64(0)
		for j := from; j < to; j++ {
			e := Event{Kind: []EventKind{ConnectionAccepted, ConnectionClosed, RouteAdded, RouteForgotten}[j%4], Remote: address(i), Suppressed: uint64((j + part) % 3)}
			n += 1 + e.Suppressed
			h.event(e)
			if j%64 == 0 {
				runtime.Gosched()
			}
		}
		mu.Lock()
		defer mu.Unlock()
		offered[i] += n
	}
	all := func(from, to int) *sync.WaitGroup {
		var offering sync.WaitGroup
		for i := range sources {
			for part := range 2 { // two goroutines for each source
				offering.Go(func() { offer(i, part, from, to) })
			}
		}
		return &offering
	}
	// The function does not return. One source alone fills its share; then all of them
	// fill the room, where a source may find no room before its share is full.
	hold <- struct{}{}
	offer(1, 0, 0, 2*sourceRoom+2)
	if st := s.Stats(); st.SourceEventsUnlisted == 0 || st.SecurityEventsDropped != 0 {
		t.Errorf("the share of one source was not full: %d without a place, %d without room", st.SourceEventsUnlisted, st.SecurityEventsDropped)
	}
	all(2*sourceRoom+2, each/2).Wait()
	if st := s.Stats(); st.SecurityEventsDropped == 0 {
		t.Errorf("the room was not full: %d without a place, %d without room", st.SourceEventsUnlisted, st.SecurityEventsDropped)
	}
	// It goes on, and stops again and again, while more is offered.
	<-hold
	offering := all(each/2, each)
	for range 200 {
		hold <- struct{}{}
		runtime.Gosched()
		<-hold
		runtime.Gosched()
	}
	_ = s.Close() // the queue gives what it has, and takes no more
	offering.Wait()
	<-s.Done()
	all(each, each+3).Wait() // for a queue that has ended
	mu.Lock()
	defer mu.Unlock()
	h.sourceMu.Lock()
	defer h.sourceMu.Unlock()
	kept := h.unplaced
	for source, w := range h.sources {
		kept += w.left
		if w.waits != 0 {
			t.Errorf("%v: %d events wait after the end", source, w.waits)
		}
	}
	total, accounted := uint64(0), noAddress+kept
	for i := range sources {
		c := got[address(i).Addr()]
		if c == nil {
			c = new(count)
		}
		total += offered[i]
		accounted += c.delivered + c.told
		if c.delivered+c.told > offered[i] {
			t.Errorf("source %d: %d delivered and %d told, of %d", i, c.delivered, c.told, offered[i])
		}
	}
	if accounted != total {
		t.Errorf("%d events were offered, and %d are delivered, told or kept (%d kept, %d told without an address)", total, accounted, kept, noAddress)
	}
	if kept == 0 {
		t.Error("nothing was kept of the events for a queue that has ended")
	}
}
