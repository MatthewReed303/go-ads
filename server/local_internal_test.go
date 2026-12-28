// SPDX-License-Identifier: MIT

package server

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/internal/transport"
)

// testRouter is a router with ports and without connections, and a link of it.
func testRouter(t *testing.T, opts ...Option) (*Router, *link, chan Event) {
	t.Helper()
	events := make(chan Event, 100)
	r, err := NewRouter(append(opts, WithEvents(func(e Event) {
		select {
		case events <- e:
		default:
		}
	}))...)
	if err != nil {
		t.Fatal(err)
	}
	r.ports = &portMap{programs: map[uint16]*program{}}
	a, b := net.Pipe()
	_ = b.Close()
	tcp := transport.NewTCP(a, 1<<10, time.Second)
	l := &link{h: r.host, t: tcp, frame: tcp.MaxData(), local: newLocal(tcp), out: make(chan outFrame, 4), conns: map[owner]*conn{}, queue: queue{wake: make(chan struct{}, 1)}}
	l.ctx, l.cancel = context.WithCancel(t.Context())
	t.Cleanup(func() { l.cancel(); _ = r.Close(); <-r.Done() })
	return r, l, events
}

func TestPortsAreUsedUp(t *testing.T) {
	r, l, events := testRouter(t, WithLimits(Limits{Clients: 1 << 16}))
	other := &program{link: l}
	for port := firstChosenPort; port < 1<<16; port++ {
		r.ports.programs[uint16(port)] = other
	}
	if p := l.register(0); p != nil {
		t.Errorf("%s was given twice", p.addr)
	}
	if e := <-events; e.Kind != ProgramRefused || !strings.Contains(e.Reason, "no port") {
		t.Errorf("%+v", e)
	}
	delete(r.ports.programs, 40000)
	if p := l.register(0); p == nil || p.addr.Port != 40000 {
		t.Errorf("%+v", p)
	}
	l.cancel()
	if l.register(5) != nil {
		t.Error("a port for a connection that has ended")
	}
	clear(r.ports.programs)
}

// A program can end between any two steps of a request to it.
func TestForwardToEnded(t *testing.T) {
	r, l, _ := testRouter(t)
	p := l.register(5)
	from := party{link: l}
	h := ams.Header{Command: adscodec.CmdRead, StateFlags: adscodec.FlagCommand}
	h.Command = adscodec.CmdAddNotification
	if code := p.admit(from, h, nil); code != adscodec.CodeOK || !p.clients[h.Source].holds() {
		t.Error(code)
	}
	if p.takeBack(p.next); len(p.waiting)+len(p.load)+len(p.clients) != 0 {
		t.Errorf("%+v", p)
	}
	l.unregister(5)
	l.drain() // the answer with the port
	if err := l.forward(h, nil, p); err != nil || r.memory.Load() != 0 || len(p.waiting) != 0 {
		t.Error(err, r.memory.Load(), p.waiting)
	}
	if f := <-l.out; len(f.b) < ams.HeaderLen {
		t.Errorf("%x", f.b)
	}
	// What is queued for a connection that has ended is dropped by whoever came last.
	r.reserve(100)
	l.cancel()
	l.put(outFrame{b: make([]byte, 100), reserved: 100})
	if n := r.memory.Load(); n != 0 {
		t.Errorf("%d bytes still counted", n)
	}
}

// A program gets its port also when others use all memory. One that never reads the
// answers loses its connection.
func TestAnswersAboutPorts(t *testing.T) {
	r, l, _ := testRouter(t)
	r.memory.Store(int64(r.cfg.limits.Memory))
	defer r.memory.Store(0)
	for i := range maxAbout {
		if err := l.control(transport.KindPortConnect, transport.Port(5)); err != nil || len(r.ports.programs) != 1 {
			t.Fatal(i, err, r.ports.programs)
		}
	}
	if err := l.control(transport.KindPortConnect, transport.Port(6)); err == nil || len(r.ports.programs) != 1 {
		t.Error(err, r.ports.programs)
	}
	l.drain()
	if err := l.control(transport.KindPortConnect, transport.Port(6)); err != nil {
		t.Error(err)
	}
	l.drain()
}

// What a client sent last does not go to the program when the client has ended.
func TestForwardOfEnded(t *testing.T) {
	r, l, _ := testRouter(t)
	p := l.register(5)
	l.drain()
	from := &program{link: l}
	from.ended.Store(true)
	h := ams.Header{Command: adscodec.CmdRead, StateFlags: adscodec.FlagCommand}
	if err := l.forward(h, from, p); err != nil || r.memory.Load() != 0 || len(p.waiting)+len(p.clients)+len(l.queue.frames) != 0 {
		t.Error(err, r.memory.Load(), p)
	}
}

// An address stays with a client that has ended until the program could be told.
func TestAddressIsNotFree(t *testing.T) {
	r, l, _ := testRouter(t)
	p := l.register(5)
	old, next := party{link: &link{h: r.host, ctx: l.ctx}, from: &program{}}, party{link: l}
	h := ams.Header{Command: adscodec.CmdAddNotification}
	if code := p.admit(old, h, nil); code != adscodec.CodeOK {
		t.Fatal(code)
	}
	old.from.ended.Store(true)
	r.memory.Store(int64(r.cfg.limits.Memory))
	if code := p.admit(next, h, nil); code != adscodec.CodeBusy {
		t.Error(code)
	}
	r.memory.Store(0)
	if code := p.admit(next, h, nil); code != adscodec.CodeOK || p.clients[h.Source].party != next {
		t.Error(code)
	}
	l.drain()
	r.memory.Store(0)
}

// The end of a party takes away what it has at programs, and looks at nothing that others
// have there: each party knows its own addresses and requests.
func TestEndOfPartyTakesItsOwn(t *testing.T) {
	r, l, _ := testRouter(t, WithLimits(Limits{Clients: 64}))
	other := &link{h: r.host, ctx: t.Context(), queue: queue{wake: make(chan struct{}, 1)}}
	var programs []*program
	for port := uint16(1); port <= 8; port++ {
		programs = append(programs, l.register(port))
	}
	l.drain()
	state := func(from ams.Addr) ams.Header {
		return ams.Header{Source: from, Command: adscodec.CmdReadState, StateFlags: adscodec.FlagCommand}
	}
	// Each program asks each other one, and a client with a route asks them all.
	far := party{link: other}
	r.mu.Lock()
	for _, to := range programs {
		for _, from := range programs {
			if code := to.admit(party{l, from}, state(from.addr), nil); code != adscodec.CodeOK {
				t.Fatal(code)
			}
		}
		if code := to.admit(far, state(nearID), nil); code != adscodec.CodeOK {
			t.Fatal(code)
		}
	}
	r.mu.Unlock()
	first := programs[0]
	if n, m := len(first.uses.claims), len(first.uses.waiting); n != 8 || m != 8 {
		t.Fatalf("the first program knows of %d addresses and %d requests", n, m)
	}
	has := func(what string, claims, waiting int) {
		t.Helper()
		for _, p := range programs[1:] {
			if len(p.clients) != claims || len(p.waiting) != waiting {
				t.Errorf("%s: %s has %d addresses and %d requests, want %d and %d", what, p.addr, len(p.clients), len(p.waiting), claims, waiting)
			}
		}
	}
	has("at first", 9, 9)
	l.unregister(1)
	has("a program ended", 8, 8)
	if first.uses.claims != nil || first.uses.waiting != nil || first.clients != nil {
		t.Error("the program that ended still knows something")
	}
	for _, p := range programs[1:] {
		if p.uses.claims[first] != nil || p.uses.waiting[first] != nil {
			t.Errorf("%s still knows the program that ended", p.addr)
		}
	}
	if other.uses.claims[first] != nil || len(other.uses.claims) != 7 || len(other.uses.waiting) != 7 {
		t.Errorf("the client with a route: %+v", other.uses)
	}
	// The end of the client with a route.
	r.mu.Lock()
	r.endLinkLocked(other)
	r.mu.Unlock()
	has("a connection ended", 7, 7)
	l.drain()
}

// An address whose client ended while the program did not read is free for the next
// client when the program can be told, and makes room then.
func TestAddressOfEndedClientMakesRoom(t *testing.T) {
	r, l, _ := testRouter(t, WithLimits(Limits{Clients: 1}))
	p := l.register(5)
	l.drain()
	gone := &link{h: r.host, queue: queue{wake: make(chan struct{}, 1)}}
	var end context.CancelFunc
	gone.ctx, end = context.WithCancel(t.Context())
	read := func(from ams.Addr) ams.Header {
		return ams.Header{Source: from, Command: adscodec.CmdReadState, StateFlags: adscodec.FlagCommand}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if code := p.admit(party{link: gone}, read(nearID), nil); code != adscodec.CodeOK {
		t.Fatal(code)
	}
	p.clients[nearID].used = true
	// The program does not read: it cannot be told.
	r.memory.Store(int64(r.cfg.limits.Memory))
	l.queue.frames, l.queue.size = append(l.queue.frames, outFrame{}), 1
	end()
	endPartyLocked(&gone.uses)
	if p.clients[nearID] == nil || len(p.waiting) != 0 {
		t.Fatal("an address was given away without a word to the program")
	}
	next := ams.Addr{NetID: nearID.NetID, Port: 1}
	if code := p.admit(party{link: l}, read(next), nil); code != adscodec.CodeNoMemory {
		t.Error("no room, and the program cannot be told:", code)
	}
	r.memory.Store(0)
	l.queue.frames, l.queue.size = nil, 0
	if code := p.admit(party{link: l}, read(next), nil); code != adscodec.CodeOK || p.clients[nearID] != nil || len(p.clients) != 1 {
		t.Error("room:", code, len(p.clients))
	}
	l.queue.frames = nil
	r.memory.Store(0)
}

// When the router cannot be told that the port is free, the connection is closed at once.
func TestGiveBackFails(t *testing.T) {
	_, l, _ := testRouter(t)
	port := uint16(5)
	l.local.port = &port
	l.giveBack()
	if err := l.local.t.WriteControl(1, nil); err == nil {
		t.Error("open")
	}
}

// The routes that logins add are limited.
func TestLearnedRoutes(t *testing.T) {
	r, _, _ := testRouter(t)
	for i := range maxLearned {
		if !r.learn(ams.NetID{1, 1, 1, 1, byte(i >> 8), byte(i)}, netip.MustParseAddr("192.0.2.20")) {
			t.Fatal(i)
		}
	}
	if r.learn(ams.NetID{2}, netip.MustParseAddr("192.0.2.20")) {
		t.Error("no limit")
	}
}

// Close cancels everything before it tells each connection why. The router can have its port
// back in between, and the reason is still that of Close.
func TestClosedWhileThePortGoesBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		id := ams.NetID{192, 0, 2, 10, 1, 1}
		r, err := NewRouter()
		if err != nil {
			t.Fatal(err)
		}
		ln, served := pipe.Listen("127.0.0.1:48898"), make(chan error, 1)
		go func() { served <- r.ServeLocal(ln, id) }()
		s, err := New(ams.Addr{NetID: id, Port: 30000})
		if err != nil {
			t.Fatal(err)
		}
		nc, err := ln.Dialer("127.0.0.1:50000")(t.Context(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		reg, err := s.registerAt(t.Context(), nc)
		if err != nil {
			t.Fatal(err)
		}
		s.cancel()
		<-reg.Done()
		if err := reg.Err(); !errors.Is(err, ErrClosed) {
			t.Error(err)
		}
		_ = s.Close()
		_ = r.Close()
		if err := <-served; !errors.Is(err, ErrClosed) {
			t.Error(err)
		}
	})
}

// Connections have 64-bit numbers. Their order is that of the numbers on every platform,
// also when two are further apart than an int can say.
func TestByConnection(t *testing.T) {
	a, b := ams.Addr{NetID: ams.NetID{1, 1, 1, 1, 1, 1}, Port: 851}, ams.Addr{NetID: ams.NetID{1, 1, 1, 1, 1, 1}, Port: 852}
	ids := []uint64{0, 1, 2, 1 << 31, 1<<31 + 1, 1 << 32, 1<<32 + 1, 1 << 62, 1 << 63, 1<<63 + 1, math.MaxUint64}
	for i, x := range ids {
		for j, y := range ids {
			if got := byConnection(ClientInfo{ConnID: x, Client: a}, ClientInfo{ConnID: y, Client: b}); i != j && got != cmp.Compare(i, j) {
				t.Errorf("%d and %d: %d", x, y, got)
			}
		}
		if byConnection(ClientInfo{ConnID: x, Client: a}, ClientInfo{ConnID: x, Client: b}) >= 0 || byConnection(ClientInfo{ConnID: x, Client: a, Device: b}, ClientInfo{ConnID: x, Client: a, Device: a}) <= 0 || byConnection(ClientInfo{ConnID: x}, ClientInfo{ConnID: x}) != 0 {
			t.Errorf("%d: the addresses do not decide", x)
		}
	}
	list := []ClientInfo{{ConnID: 1 << 63}, {ConnID: 1<<31 + 5}, {ConnID: 3}, {ConnID: math.MaxUint64}, {ConnID: 4}}
	slices.SortFunc(list, byConnection)
	if !slices.IsSortedFunc(list, func(x, y ClientInfo) int { return cmp.Compare(x.ConnID, y.ConnID) }) {
		t.Error(list)
	}
}

// A count for a field of 32 bits, and the frame of a transport, stay in the range of the
// limits whatever the number is.
func TestCount32(t *testing.T) {
	type pair struct {
		n    int
		want uint32
	}
	for _, c := range []pair{{0, 0}, {1, 1}, {1 << 20, 1 << 20}, {math.MaxInt32, math.MaxInt32}, {math.MaxInt, math.MaxInt32}, {-1, 0}, {math.MinInt, 0}} {
		if got := count32(c.n); got != c.want {
			t.Errorf("%d: %d", c.n, got)
		}
	}
	for _, c := range []pair{{minFrameData, minFrameData}, {223, 223}, {16 << 20, 16 << 20}, {math.MaxInt32, math.MaxInt32}, {math.MaxInt, math.MaxInt32}, {0, minFrameData}, {-1, minFrameData}} {
		if got := (Limits{FrameData: c.n}).frame(); got != c.want {
			t.Errorf("a frame of %d: %d", c.n, got)
		}
	}
	if l, err := (Limits{}).withDefaults(); err != nil || l.frame() != 16<<20 {
		t.Error(l, err)
	}
}
