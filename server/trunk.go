// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/handshake"
	"github.com/otfabric/go-ads/internal/transport"
)

// forwarding is a device on another machine, and everybody who uses it. The mutex of the
// host guards what is behind the empty line.
type forwarding struct {
	h              *host
	target, source ams.NetID
	address        string
	rules          map[ams.NetID]map[uint16]permission
	tls            *handshake.Client // nil without
	wait           time.Duration
	dial           func(ctx context.Context, network, address string) (net.Conn, error)

	at     netip.Addr // where the device is; from the last connection when the address is a name
	trunk  *trunk     // nil without a connection, and without an attempt
	retry  time.Time  // nobody connects before
	guests map[guestKey]*guest
	ports  map[uint16]*guest // of those that have ended, too, until the device has answered them
	unsure map[uint16]bool   // where the device may still have something of a guest
	last   uint16            // the port that was given last
	held   map[uint32]*loan
	shared map[atPort]int // how many handles of symbols and files are the same at the device
}

type guestKey struct {
	link   *link
	client ams.Addr
}

// guest is a client with its source port at the device.
type guest struct {
	party
	client  ams.Addr
	port    uint16
	left    bool // it has ended, and the device has not answered everything
	unsure  bool // the device may keep something of it
	fresh   bool // nobody had the port before, of whom the device may have something
	waiting int  // requests
	adding  int  // of these, for subscriptions
	count   [kinds]int
	held    map[uint32]*loan
	subs    map[atPort]*loan
	last    time.Time
	kept    int64           // bytes of samples that wait for the answer with their handle
	ended   map[atPort]bool // subscriptions that it had: a late sample is none of a new one
}

// counted returns the counts of a connection for each kind of handle: the limits are for
// the connection, all its clients together, and not for each of its addresses.
func (c *link) counted() [kinds]*atomic.Int32 {
	return [kinds]*atomic.Int32{aSymbol: &c.handles, aSubscription: &c.subs, aFile: &c.files}
}

// fewer is for handles of a kind that the client has not any more, or does not get.
func (g *guest) fewer(kind holds, n int) {
	g.count[kind] -= n
	g.link.counted()[kind].Add(-some32(n))
}

// forgetEnded forgets the subscriptions that the client had, which its connection counts.
func (g *guest) forgetEnded() {
	g.link.ended -= len(g.ended)
	clear(g.ended)
}

func (g *guest) gone() bool { return g.left || g.party.gone() }

// atPort is a handle of the device: at one of its ports, and of a kind.
type atPort struct {
	port   uint16
	kind   holds
	handle uint32
}

// loan is a handle of a guest, which knows it by number.
type loan struct {
	atPort
	number uint32
	guest  *guest
	early  bool // a sample came before the answer with the handle
	// kept has such samples, until the client can know the handle.
	kept []adscodec.Sample
}

const (
	maxKept      = 1 << 20 // bytes of the samples that wait, for each client
	maxEnded     = 1 << 14 // subscriptions that have ended, of a connection; after that no sample waits
	keptOverhead = 64      // for each of them
)

// trunk is one connection to the device, or the attempt to get it.
type trunk struct {
	f      *forwarding
	ctx    context.Context
	cancel context.CancelFunc
	wake   chan struct{} // capacity 1

	// The mutex of the host guards these.
	conn    transport.Conn // nil until there is one
	since   time.Time      // when
	ended   bool
	queue   []queued
	size    int64
	waiting map[uint32]*asked
	next    uint32
	load    map[*link]int
}

type queued struct {
	id       uint32
	b        []byte
	reserved int64
}

// asked is a request that waits for its answer. It is not sent, or it may be.
type asked struct {
	guest   *guest
	header  ams.Header // as the client sent it
	q       *apart
	used    []*loan // for each part
	since   time.Time
	sent    bool
	tidying bool // the router sent it, after the client has ended
}

// reset forgets every client. No number that a client has leads anywhere after that.
func (f *forwarding) reset() {
	if f.unsure == nil {
		f.unsure = map[uint16]bool{}
	}
	for port := range f.ports {
		f.unsure[port] = true
	}
	for _, g := range f.ports {
		f.h.memory.Add(-g.kept)
		g.kept = 0
		for kind, n := range g.count { // the connection has them no more
			g.fewer(holds(kind), n)
		}
		g.forgetEnded()
	}
	f.guests, f.ports, f.held, f.shared = map[guestKey]*guest{}, map[uint16]*guest{}, map[uint32]*loan{}, map[atPort]int{}
}

// admitLocked queues a request for the device, or says why not. Then the frame is still
// that of the caller.
func (f *forwarding) admitLocked(who party, h ams.Header, q *apart, b []byte, held *lease) adscodec.ReturnCode {
	reserved := held.n
	if f.h.forwards[f.target] != f || who.gone() { // who is gone gets no answer either
		return adscodec.CodeHostUnreachable
	}
	now := time.Now()
	t := f.trunk
	if t == nil {
		if now.Before(f.retry) {
			return adscodec.CodeHostUnreachable
		}
		t = f.connectLocked()
	}
	full := func() bool { return len(t.waiting) >= maxWaiting || t.load[who.link] >= maxWaiting/share }
	if full() {
		t.pruneLocked(now)
		if full() {
			return adscodec.CodeBusy
		}
	}
	if len(t.queue) > 0 && t.size+reserved > int64(f.h.cfg.limits.Memory/share) {
		return adscodec.CodeBusy
	}
	// Everything is checked before anything changes: a request goes as a whole or not.
	used := make([]*loan, len(q.parts))
	g := f.guests[guestKey{who.link, h.Source}]
	if g != nil && g.gone() {
		return adscodec.CodeBusy // another program had the address a moment ago
	}
	var makes [kinds]int
	got := 0 // by the device
	foreign := false
	for i, p := range q.parts {
		if q.refused != nil && q.refused[i] != adscodec.CodeOK { // by the authorizer: nothing of it counts
			continue
		}
		if p.uses != nil {
			u := f.held[handleIn(p.uses)]
			if code := f.mayUse(g, u, p, h.Target.Port); code != adscodec.CodeOK {
				if !q.refuse(i, code) {
					return code
				}
				foreign = foreign || code == adscodec.CodeAccessDenied
				continue
			}
			used[i] = u
		}
		got++
		if p.makes {
			makes[p.made]++
		}
	}
	if q.refused != nil {
		if n := q.longest(func(int) bool { return true }); n > q.most || n+8 > int64(f.h.cfg.limits.FrameData) {
			return adscodec.CodeInvalidSize
		}
		if foreign {
			who.link.refused(h, adscodec.CodeAccessDenied, notYours)
		}
		if got == 0 { // the frame is not sent: who reserved its memory gives it back
			who.link.deliverLocked(answerFrame(h, adscodec.CodeOK, q.refusedAll()), who)
			return adscodec.CodeOK
		}
	}
	limits := [kinds]int{aSymbol: f.h.cfg.limits.Handles, aSubscription: f.h.cfg.limits.Subscriptions, aFile: maxGuestFiles}
	for kind, n := range makes {
		if n > 0 && (n > limits[kind] || g != nil && g.count[kind]+n > limits[kind] || !f.numbersLeft(n)) {
			return adscodec.CodeNoMoreHandles
		}
	}
	// The connection has its limits for all its clients together, here and at the devices
	// of the process: an address is no client of its own for them.
	counters := who.link.counted()
	giveBack := func(until int) {
		for kind := range until {
			counters[kind].Add(-some32(makes[kind]))
		}
	}
	for kind, n := range makes {
		if !takeSome(counters[kind], n, limits[kind]) {
			giveBack(kind)
			return adscodec.CodeNoMoreHandles
		}
	}
	if g == nil {
		if g = f.newGuestLocked(who, h.Source); g == nil {
			giveBack(int(kinds))
			return adscodec.CodeNoMemory
		}
	}
	for i, u := range used {
		if u != nil {
			putHandle(q.parts[i].uses, u.handle)
		}
	}
	for kind, n := range makes {
		g.count[kind] += n
	}
	g.adding += makes[aSubscription]
	if q.refused != nil {
		h, b = q.leaveOut(h, b)
	}
	q.forgetFrame()
	g.last = now
	t.askLocked(&asked{guest: g, header: h, q: q, used: used, since: now}, b, held.pass())
	return adscodec.CodeOK
}

// mayUse says whether a handle is one of the client, for what the part does with it.
func (f *forwarding) mayUse(g *guest, u *loan, p part, port uint16) adscodec.ReturnCode {
	switch {
	case u != nil && u.guest != g:
		return adscodec.CodeAccessDenied
	case u != nil && u.kind == p.kind && u.port == port:
		return adscodec.CodeOK
	case p.kind == aSubscription:
		return adscodec.CodeInvalidNotifyHandle
	case p.kind == aFile:
		return adscodec.CodeNotFound
	}
	return adscodec.CodeSymbolNotFound
}

// frameOf makes a frame of a header, with its length or another one, and a body.
func frameOf(h ams.Header, body []byte) []byte {
	h.Length = count32(len(body))
	return append(h.Append(nil), body...)
}

// maxGuestFiles is how many files and searches the clients of a connection can have at
// devices on other machines, all together.
const maxGuestFiles = 256

// numbersLeft reports whether there are n more numbers for handles, with those on their
// way. It is 2^32 in the life of the router, for all its forwardings together: a number
// that a client kept means nothing after StopForwarding and Forward either.
func (f *forwarding) numbersLeft(n int) bool {
	pending := maxWaiting * f.h.cfg.limits.SumItems
	return int64(f.h.number)+int64(pending)+int64(n) < 1<<32-1
}

// newGuestLocked gives a client its source port, or returns nil when there is no room.
func (f *forwarding) newGuestLocked(who party, client ams.Addr) *guest {
	room := func() bool {
		n := 0
		for key := range f.guests {
			if key.link == who.link {
				n++
			}
		}
		return n < who.link.most() && len(f.guests) < f.h.cfg.limits.Clients
	}
	if !room() {
		for _, g := range f.guests { // those that have nothing
			if g.waiting == 0 && len(g.held) == 0 {
				f.leaveLocked(g)
			}
		}
		if !room() {
			return nil
		}
	}
	port, fresh := f.freePort()
	if port == 0 {
		return nil
	}
	delete(f.unsure, port)
	g := &guest{party: who, client: client, port: port, fresh: fresh, held: map[uint32]*loan{}, subs: map[atPort]*loan{}, ended: map[atPort]bool{}}
	f.guests[guestKey{who.link, client}], f.ports[port] = g, g
	return g
}

// freePort returns the port that was free for the longest time. One where the device may
// still have something comes after all others.
func (f *forwarding) freePort() (port uint16, fresh bool) {
	for _, fresh := range []bool{true, false} {
		for range firstChosenPort {
			f.last = max(f.last+1, firstChosenPort)
			if f.ports[f.last] == nil && f.unsure[f.last] != fresh {
				return f.last, fresh
			}
		}
	}
	return 0, false
}

// endGuestsLocked ends the clients that are not there any more.
func (h *host) endGuestsLocked(gone func(*guest) bool) (some bool) {
	for _, f := range h.forwards {
		for _, g := range f.guests {
			if gone(g) {
				some = true
				f.leaveLocked(g)
			}
		}
	}
	return some
}

// leaveLocked ends a client. What it has at the device is released, and its port is free
// when the device has answered all of that.
func (f *forwarding) leaveLocked(g *guest) {
	delete(f.guests, guestKey{g.link, g.client})
	g.left = true
	for _, u := range g.held {
		f.releaseLocked(u)
	}
	f.settleLocked(g)
}

// settleLocked frees the port of a client that has ended, when nothing waits for it.
func (f *forwarding) settleLocked(g *guest) {
	if !g.left || g.waiting > 0 || f.ports[g.port] != g {
		return
	}
	delete(f.ports, g.port)
	g.forgetEnded()
	if g.unsure {
		f.unsure[g.port] = true
	}
}

// holdLocked gives a handle of the device a number.
func (f *forwarding) holdLocked(g *guest, at atPort) *loan {
	if u := g.subs[at]; u != nil && at.kind == aSubscription {
		if u.early {
			u.early = false // samples were faster than the answer, and follow it
			return u
		}
		f.letGoLocked(u) // the device gives the number again: it has forgotten the old one
	}
	f.h.number++
	u := &loan{atPort: at, number: f.h.number, guest: g}
	f.held[u.number], g.held[u.number] = u, u
	if at.kind == aSubscription {
		g.subs[at] = u
	} else {
		f.shared[at]++
	}
	return u
}

// letGoLocked forgets a handle.
func (f *forwarding) letGoLocked(u *loan) {
	if f.held[u.number] != u {
		return
	}
	delete(f.held, u.number)
	delete(u.guest.held, u.number)
	f.h.stats.unrouted.Add(uint64(len(f.takeKeptLocked(u))))
	if !u.early {
		u.guest.fewer(u.kind, 1)
	}
	if u.kind == aSubscription {
		delete(u.guest.subs, u.atPort)
		// At maxEnded no sample waits for an answer any more (samplesLocked), so there is
		// nothing to tell apart.
		if l := u.guest.link; !u.early && !u.guest.ended[u.atPort] && l.ended < maxEnded {
			u.guest.ended[u.atPort] = true
			l.ended++
		}
	} else if f.shared[u.atPort]--; f.shared[u.atPort] == 0 {
		delete(f.shared, u.atPort)
	}
}

// releaseLocked releases a handle at the device, for a client that has ended.
func (f *forwarding) releaseLocked(u *loan) {
	f.letGoLocked(u)
	t, g := f.trunk, u.guest
	if t == nil || f.shared[u.atPort] > 0 { // somebody else has the same one
		return
	}
	h := ams.Header{Target: ams.Addr{NetID: f.target, Port: u.port}, StateFlags: adscodec.FlagCommand}
	handle := adscodec.AppendHandle(nil, u.handle)
	var body []byte
	switch u.kind {
	case aSubscription:
		h.Command, body = adscodec.CmdDeleteNotification, handle
	case aFile:
		h.Command = adscodec.CmdReadWrite
		body, _ = adscodec.ReadWriteRequest{Group: adscodec.GroupFileClose, Offset: u.handle}.Append(nil)
	default:
		h.Command = adscodec.CmdWrite
		body, _ = adscodec.WriteRequest{Group: adscodec.GroupReleaseHandle, Data: handle}.Append(nil)
	}
	h.Length = count32(len(body))
	held, ok := f.h.held(forwardOverhead + ams.HeaderLen + int64(len(body)))
	defer held.free()
	if !ok {
		g.unsure = true
		return
	}
	b := append(h.Append(make([]byte, 0, ams.HeaderLen+len(body))), body...)
	t.askLocked(&asked{guest: g, header: h, q: &apart{command: h.Command}, since: time.Now(), tidying: true}, b, held.pass())
}

// askLocked queues a frame, with the source and an invoke ID of the router.
func (t *trunk) askLocked(a *asked, b []byte, reserved int64) {
	for {
		t.next++
		if t.waiting[t.next] == nil {
			break
		}
	}
	h := a.header
	h.Source, h.InvokeID = ams.Addr{NetID: t.f.source, Port: a.guest.port}, t.next
	h.Append(b[:0])
	t.waiting[t.next] = a
	a.guest.waiting++
	t.load[a.guest.link]++
	t.queue = append(t.queue, queued{t.next, b, reserved})
	t.size += reserved
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// takeLocked ends the wait for an answer.
func (t *trunk) takeLocked(id uint32) *asked {
	a := t.waiting[id]
	delete(t.waiting, id)
	a.guest.waiting--
	if t.load[a.guest.link]--; t.load[a.guest.link] == 0 {
		delete(t.load, a.guest.link)
	}
	return a
}

// unansweredLocked is for a request that gets no answer any more, or a useless one.
func (t *trunk) unansweredLocked(a *asked) {
	g := a.guest
	for i, p := range a.q.parts {
		if p.makes && !a.q.left(i) {
			g.fewer(p.made, 1)
			if p.made == aSubscription {
				g.adding--
			}
		}
	}
	if a.sent {
		g.unsure = true
		if !a.tidying && a.q.changes() {
			t.f.eventLocked(ChangeUnknown, a, 0)
		}
	} else if !g.gone() {
		g.link.deliverLocked(refusal(a.header, adscodec.CodeHostUnreachable), g.party)
	}
	t.f.settleLocked(g)
}

// eventLocked reports what became of a request.
func (f *forwarding) eventLocked(kind EventKind, a *asked, code adscodec.ReturnCode) {
	l := a.guest.link
	f.h.event(Event{Kind: kind, ConnID: l.id, Remote: l.remote, Source: a.header.Source, Target: a.header.Target, InvokeID: a.header.InvokeID,
		Command: a.header.Command, Group: a.q.group, Offset: a.q.offset, Code: code})
}

// pruneLocked forgets requests that the device has not answered for a long time.
func (t *trunk) pruneLocked(now time.Time) {
	for id, a := range t.waiting {
		if a.sent && now.Sub(a.since) > waitingAge {
			t.unansweredLocked(t.takeLocked(id))
		}
	}
}

var errSlow = errors.New("it does not read what a device on another machine sends")

// deliverLocked gives a frame to a client. One that does not read loses its connection: the
// others wait for nobody.
func (c *link) deliverLocked(f outFrame, to party) {
	if f.reserved == 0 {
		held, ok := c.h.held(forwardOverhead + int64(len(f.b)))
		defer held.free()
		if !ok {
			c.h.stats.unrouted.Add(1)
			return
		}
		f.reserved = held.pass() // put has it from here, also when it drops the frame
	}
	f.of = to.of()
	if !c.put(f) && c.ctx.Err() == nil {
		c.h.stats.unrouted.Add(1)
		c.h.goLocked(true, c, func() { c.lose(errSlow) })
	}
}

// connectLocked begins to connect. Requests can be queued at once.
func (f *forwarding) connectLocked() *trunk {
	t := &trunk{f: f, wake: make(chan struct{}, 1), waiting: map[uint32]*asked{}, load: map[*link]int{}}
	t.ctx, t.cancel = context.WithCancel(f.h.ctx)
	f.trunk = t
	f.h.goLocked(true, t, t.run)
	return t
}

// connected notes the connection, and starts to send on it.
func (t *trunk) connected(conn transport.Conn, at netip.AddrPort) {
	h := t.f.h
	h.mu.Lock()
	defer h.mu.Unlock()
	t.conn, t.since = conn, time.Now()
	if at.Addr().IsValid() {
		t.f.at = at.Addr()
	}
	h.goLocked(true, t, t.write)
}

// unsent notes that a request did not go to the device.
func (t *trunk) unsent(id uint32) {
	h := t.f.h
	h.mu.Lock()
	defer h.mu.Unlock()
	if a := t.waiting[id]; a != nil {
		a.sent = false
	}
}

// run connects, and reads until the connection ends.
func (t *trunk) run() {
	conn, at, router, err := t.connect()
	if err != nil {
		t.end(fmt.Errorf("connect: %w", err))
		return
	}
	defer context.AfterFunc(t.ctx, t.f.h.guarded(t, func() { _ = conn.Close() }))()
	h := t.f.h
	t.connected(conn, at)
	h.event(Event{Kind: DeviceConnected, Remote: at, Source: ams.Addr{NetID: router}, Target: ams.Addr{NetID: t.f.target}})
	for {
		head, err := conn.Next()
		if err == nil {
			err = t.frame(head)
		}
		if err != nil {
			if errors.Is(err, transport.ErrFraming) {
				h.stats.malformed.Add(1)
			}
			t.end(err)
			return
		}
	}
}

// connect also returns the NetID that the router there has proved, with TLS.
func (t *trunk) connect() (conn transport.Conn, at netip.AddrPort, router ams.NetID, err error) {
	f, cfg := t.f, t.f.h.cfg
	ctx, cancel := context.WithTimeout(t.ctx, f.wait)
	defer cancel()
	nc, err := f.dial(ctx, "tcp", f.address)
	if err != nil {
		return nil, at, router, err
	}
	at = remoteAddr(nc)
	if f.tls == nil {
		return transport.NewTCP(nc, cfg.limits.frame(), cfg.ioTimeout), at, router, nil
	}
	c, about, err := f.tls.Connect(ctx, nc, f.wait, f.source)
	if err != nil {
		return nil, at, router, err
	}
	return transport.NewBare(c, cfg.limits.frame(), cfg.ioTimeout), at, about.Router, nil
}

// write sends what is queued.
func (t *trunk) write() {
	for {
		q, ok := t.nextFrame()
		if !ok {
			select {
			case <-t.wake:
				continue
			case <-t.ctx.Done():
				return
			}
		}
		n, err := t.wire(q)
		if err != nil {
			if n == 0 {
				t.unsent(q.id)
			}
			t.end(fmt.Errorf("send: %w", err))
			return
		}
	}
}

// wire writes a frame that has left the queue, and gives its memory back, however the
// writing ends.
func (t *trunk) wire(q queued) (int, error) {
	defer t.f.h.memory.Add(-q.reserved)
	t.f.h.at("device write")
	return t.conn.Write(q.b)
}

// nextFrame returns the next frame that is worth sending. From then on nobody knows whether
// the device has it.
func (t *trunk) nextFrame() (queued, bool) {
	h := t.f.h
	h.mu.Lock()
	defer h.mu.Unlock()
	for len(t.queue) > 0 {
		q := t.queue[0]
		t.queue[0] = queued{}
		t.queue = t.queue[1:]
		t.size -= q.reserved
		a := t.waiting[q.id]
		if a.tidying || !a.guest.gone() && time.Since(a.since) <= t.f.wait {
			a.sent = true
			return q, true
		}
		h.memory.Add(-q.reserved)
		t.unansweredLocked(t.takeLocked(q.id))
	}
	return queued{}, false
}

// failed ends the connection to the device after a panic of the server on one of its
// goroutines: the clients are told as when the device is lost.
func (t *trunk) failed() { t.end(errPanic) }

// end ends the connection, or the attempt, and tells the clients what is known.
func (t *trunk) end(reason error) {
	f, h := t.f, t.f.h
	at, first := t.ending()
	if !first {
		return
	}
	t.cancel()
	h.event(Event{Kind: DeviceLost, Remote: netip.AddrPortFrom(at, 0), Target: ams.Addr{NetID: f.target}, Reason: reason.Error()})
}

// ending ends the connection for the forwarding, and reports whether this call is the
// first to do so. It returns where the device was.
func (t *trunk) ending() (at netip.Addr, first bool) {
	f, h := t.f, t.f.h
	h.mu.Lock()
	defer h.mu.Unlock()
	if t.ended {
		return at, false
	}
	t.ended = true
	f.trunk = nil
	if t.conn == nil || time.Since(t.since) < retryAfter {
		f.retry = time.Now().Add(retryAfter)
	}
	for _, q := range t.queue {
		h.memory.Add(-q.reserved)
	}
	t.queue = nil
	for id := range t.waiting {
		t.unansweredLocked(t.takeLocked(id))
	}
	now := time.Now()
	for _, g := range f.guests {
		if !g.gone() {
			f.tellEndLocked(g, now)
		}
	}
	f.reset()
	return f.at, true
}

// tellEndLocked gives a client a sample without data for each of its subscriptions.
func (f *forwarding) tellEndLocked(g *guest, now time.Time) {
	samples := map[uint16][]adscodec.Sample{}
	for _, u := range g.subs {
		if !u.early {
			samples[u.port] = append(samples[u.port], adscodec.Sample{Handle: u.number, Time: now})
		}
	}
	for port, s := range samples {
		g.link.deliverLocked(f.samples(g, port, s), g.party)
	}
}

// samples makes a notification frame for a client.
func (f *forwarding) samples(g *guest, port uint16, s []adscodec.Sample) outFrame {
	body, _ := adscodec.AppendNotification(nil, s) // it is not larger than what came in one frame
	h := ams.Header{Target: g.client, Source: ams.Addr{NetID: f.target, Port: port}, Command: adscodec.CmdNotification, StateFlags: adscodec.FlagCommand, Length: count32(len(body))}
	return outFrame{b: append(h.Append(nil), body...), notification: true}
}

// frame handles one that came from the device.
func (t *trunk) frame(head ams.Header) error {
	f, h := t.f, t.f.h
	b, held, err := h.wholeFrame(t.conn, head)
	defer held.free()
	if err != nil {
		return err
	}
	h.at("device read")
	var body []byte
	if b != nil {
		body = b[ams.HeaderLen:]
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if t.ended {
		return nil
	}
	answer := head.StateFlags&adscodec.FlagResponse != 0
	g := f.ports[head.Target.Port]
	switch {
	case g == nil || head.Target.NetID != f.source || head.Source.NetID != f.target:
	case !answer && head.Command == adscodec.CmdNotification && head.ErrorCode == 0 && b != nil:
		f.samplesLocked(g, head.Source.Port, body)
		return nil
	case answer:
		if t.answerLocked(g, head, b, &held) {
			return nil
		}
	}
	h.stats.unrouted.Add(1)
	return nil
}

// samplesLocked passes on the samples of subscriptions that the client has. One that came
// late, for somebody before, is dropped.
func (f *forwarding) samplesLocked(g *guest, port uint16, body []byte) {
	n, err := adscodec.ParseNotification(body, true)
	if err != nil {
		f.h.stats.malformed.Add(1)
		return
	}
	var mine []adscodec.Sample
	var over []*loan
	for s := range n.Samples() {
		at := atPort{port, aSubscription, s.Handle}
		u := g.subs[at]
		if u == nil && g.fresh && g.adding > 0 && !g.ended[at] && g.link.ended < maxEnded && len(g.subs) < f.h.cfg.limits.Subscriptions {
			u = f.holdLocked(g, at)
			u.early = true
		}
		if u == nil || g.gone() {
			f.h.stats.unrouted.Add(1)
			continue
		}
		s.Handle = u.number
		if u.early {
			f.keepLocked(u, s)
			continue
		}
		mine = append(mine, s)
		if len(s.Data) == 0 {
			over = append(over, u)
		}
	}
	if len(mine) > 0 {
		g.link.deliverLocked(f.samples(g, port, mine), g.party)
	}
	for _, u := range over {
		f.letGoLocked(u)
	}
}

// keepLocked keeps a sample until the client has the answer with the handle: a client may
// drop one with a handle that it does not know, and a subscription on change has no other
// until the value changes. When there is no room, the first ones stay.
func (f *forwarding) keepLocked(u *loan, s adscodec.Sample) {
	size := int64(len(s.Data)) + keptOverhead
	if u.guest.kept+size > maxKept {
		f.h.stats.unrouted.Add(1)
		return
	}
	held, ok := f.h.held(size)
	defer held.free()
	if !ok {
		f.h.stats.unrouted.Add(1)
		return
	}
	s.Data = bytes.Clone(s.Data) // the frame goes
	u.kept = append(u.kept, s)
	u.guest.kept += held.pass()
}

// takeKeptLocked returns the samples that waited, and gives their memory back.
func (f *forwarding) takeKeptLocked(u *loan) []adscodec.Sample {
	kept := u.kept
	u.kept = nil
	for _, s := range kept {
		size := int64(len(s.Data)) + keptOverhead
		u.guest.kept -= size
		f.h.memory.Add(-size)
	}
	return kept
}

// passKeptLocked passes on what waited for an answer that the client was just sent, each
// sample as it came and in this order.
func (f *forwarding) passKeptLocked(g *guest) {
	if g.kept == 0 {
		return
	}
	for _, u := range g.subs {
		if u.early {
			continue
		}
		for _, s := range f.takeKeptLocked(u) {
			g.link.deliverLocked(f.samples(g, u.port, []adscodec.Sample{s}), g.party)
			if len(s.Data) == 0 {
				f.letGoLocked(u)
				break
			}
		}
	}
}

// answerLocked passes an answer on. It returns false when nobody waits for it, or it is of
// no use. The memory of the frame goes with it into the queue of the client; of a frame
// that is not passed on, the caller gives it back.
func (t *trunk) answerLocked(g *guest, head ams.Header, b []byte, held *lease) bool {
	f := t.f
	a := t.waiting[head.InvokeID]
	if a == nil || !a.sent || a.guest != g || a.header.Target != head.Source || a.header.Command != head.Command {
		return false
	}
	t.takeLocked(head.InvokeID)
	f.h.at("device answer")
	if a.tidying {
		f.settleLocked(g)
		return true
	}
	var code adscodec.ReturnCode
	var all []answered
	err := adscodec.ErrMalformed // without memory for it
	var body []byte
	more := int64(0)
	if b != nil {
		if code, all, body, err = a.q.answers(head, b[ams.HeaderLen:]); err != nil {
			f.h.stats.malformed.Add(1)
		} else if more = int64(len(body)) - int64(head.Length); more > 0 && !held.more(more) {
			err = adscodec.ErrMalformed
		}
	}
	if err != nil {
		t.unansweredLocked(a)
		return false
	}
	for i, p := range a.q.parts {
		f.partLocked(g, a, i, p, all[i])
	}
	if more > 0 { // with the parts that the device did not get
		head.Length = count32(len(body))
		b = frameOf(head, body)
	}
	if g.adding == 0 {
		for _, u := range g.subs {
			if u.early { // of nothing that the client asked for
				f.letGoLocked(u)
			}
		}
	}
	if a.q.changes() {
		kind := ChangeDone
		if code != adscodec.CodeOK {
			kind = ChangeRefused
		}
		f.eventLocked(kind, a, code)
	}
	if g.gone() {
		if g.left {
			for _, u := range g.held { // that came with this answer
				f.releaseLocked(u)
			}
		}
		f.settleLocked(g)
		return true
	}
	head.Target, head.Source, head.InvokeID = a.header.Source, a.header.Target, a.header.InvokeID
	head.Append(b[:0])
	g.link.deliverLocked(outFrame{b: b, reserved: held.pass()}, g.party)
	f.passKeptLocked(g)
	return true
}

// partLocked keeps the account of the handles.
func (f *forwarding) partLocked(g *guest, a *asked, i int, p part, r answered) {
	if a.q.left(i) {
		return
	}
	ok := r.code == adscodec.CodeOK
	if p.makes {
		if p.made == aSubscription {
			g.adding--
		}
		if ok {
			putHandle(r.handle, f.holdLocked(g, atPort{a.header.Target.Port, p.made, handleIn(r.handle)}).number)
		} else {
			g.fewer(p.made, 1)
		}
	}
	u := a.used[i]
	switch {
	case u == nil:
	case p.ends && (ok || r.code == adscodec.CodeInvalidNotifyHandle), p.repeat && !ok:
		// A search ends with its last file, and the device has forgotten it.
		f.letGoLocked(u)
	case p.repeat:
		putHandle(r.handle, u.number)
	}
}
