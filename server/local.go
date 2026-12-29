// SPDX-License-Identifier: MIT

package server

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/transport"
)

// Errors of a registration at an AMS router.
var (
	// ErrPortRefused reports that the router did not give the port, most likely because
	// another program has it. The router does not say why.
	ErrPortRefused = transport.ErrPortRefused
	// ErrRouterStopped reports that the router said that it stops.
	ErrRouterStopped = transport.ErrRouterStopped
)

var errGivenBack = errors.New("the router has the port again")

// local is what a link has more when programs of one machine talk over it: that of a
// program to our Router, or that of our Server to the router of the machine.
type local struct {
	t *transport.TCP

	// Of a Server that has a port of another router. That router decides who may send.
	port   *uint16
	reason error         // why it ended; to read after over
	over   chan struct{} // closed when the connection has ended and the port was given back
	broken atomic.Bool   // the connection is: nobody can be told
	hangUp *time.Timer   // closes the connection when the router does not answer

	// Of a program at our Router: its ports. The mutex of the host guards them.
	programs map[uint16]*program
	stops    bool // the Router does, and says so before the connection ends; to read after close
}

func newLocal(t *transport.TCP) *local { return &local{t: t, programs: map[uint16]*program{}} }

// queue has the frames that programs and clients sent to the one on this connection.
// Unlike with out, whoever adds one never waits: somebody who does not read must not
// hold up the others.
type queue struct {
	mu     sync.Mutex
	frames []outFrame
	size   int64
	about  int           // frames about ports, which are small and not in size
	wake   chan struct{} // capacity 1
}

// gives reports whether the end has to tell the router that the port is free.
func (c *link) gives() bool {
	return c.local != nil && c.local.port != nil && !c.local.broken.Load()
}

func (c *link) giveBack() {
	if c.gives() && c.local.t.WriteControl(transport.KindPortClose, transport.Port(*c.local.port)) != nil {
		c.hangUp()
	}
}

// sayStopped tells a program that the Router stops, as the one of TwinCAT was seen to do.
func (c *link) sayStopped() {
	if c.local == nil {
		return
	}
	// The context can end before close has run, as Close of the router ends all of them at
	// once: this waits for it, or does it.
	c.close(ErrClosed)
	if c.local.stops {
		_ = c.local.t.WriteControl(transport.KindRouterNote, binary.LittleEndian.AppendUint32(nil, transport.NoteStopped))
		c.hangUp()
	}
}

// failed ends the connection after a panic of the server on one of its goroutines.
func (c *link) failed() { c.lose(errPanic) }

// hangUp closes the connection below: see host.shut.
func (c *link) hangUp() { c.h.shut("connection", c.t.Close) }

// lose ends a connection that cannot be used any more.
func (c *link) lose(reason error) {
	if c.local != nil {
		c.local.broken.Store(true)
	}
	if c.ctx.Err() != nil {
		reason = ErrClosed // Close cancels first; what came here is what followed from it
	}
	defer c.hangUp() // when it has ended already, and waits for the port
	c.close(reason)
}

// portMap is what a Router knows about the programs on its machine. The mutex of the
// host guards it.
type portMap struct {
	id       ams.NetID
	programs map[uint16]*program
	last     uint16 // the last one that the router chose
}

// program is one registration. When it has ended, the next one with its port is another
// program.
type program struct {
	link  *link
	addr  ams.Addr
	ended atomic.Bool

	// The mutex of the host guards these. A request gets a number of its own on the way
	// to the program, so that its answer finds who asked, and nobody else: a later
	// owner of the same port can use the same invoke ID.
	waiting map[uint32]waiting
	next    uint32
	load    map[*link]int // how many of them are of a connection
	clients map[ams.Addr]*claim
	uses    uses // what it has at other programs
}

// uses is what a party has at programs: the addresses that it uses there, and its
// requests that wait. The end of a party costs what it has, whatever the others have.
// The mutex of the host guards it.
type uses struct {
	claims  map[*program]map[ams.Addr]struct{}
	waiting map[*program]map[uint32]struct{}
}

func note[K comparable](m *map[*program]map[K]struct{}, at *program, key K) {
	if *m == nil {
		*m = map[*program]map[K]struct{}{}
	}
	if (*m)[at] == nil {
		(*m)[at] = map[K]struct{}{}
	}
	(*m)[at][key] = struct{}{}
}

func unnote[K comparable](m map[*program]map[K]struct{}, at *program, key K) {
	if of := m[at]; of != nil {
		if delete(of, key); len(of) == 0 {
			delete(m, at)
		}
	}
}

// claim says who uses an address at a program. The program sees the address only: when
// two connections used one, each would get the samples of the other, and end what the
// other has. So the second one waits until the first has ended.
type claim struct {
	party
	subs     map[uint32]bool // the handles of its notifications
	unsure   int             // requests for one whose answer is not known
	requests int             // that wait for an answer
	used     bool            // the program got a request of it
	sums     bool            // one of them was a sum of notifications, whose handles the router does not read
}

// holds reports whether the program may have a notification for the client.
func (c *claim) holds() bool { return len(c.subs)+c.unsure > 0 || c.sums }

func (p *program) hasEnded() bool { return p.ended.Load() }

// party is who sent a request: a program, or a client with a route.
type party struct {
	link *link
	from *program // nil for a client with a route
}

func (p party) gone() bool { return p.link.ctx.Err() != nil || p.from != nil && p.from.hasEnded() }

// uses returns where the party keeps what it has at programs.
func (p party) uses() *uses {
	if p.from != nil {
		return &p.from.uses
	}
	return &p.link.uses
}

// of returns the ender for a frame to the party.
func (p party) of() ender {
	if p.from == nil {
		return nil
	}
	return p.from
}

type waiting struct {
	*claim
	header ams.Header
	handle uint32 // that it wants to delete
	since  time.Time
}

const (
	// firstChosenPort is the first one for a program that asks for any: Beckhoff has 32768
	// to 65535 for clients.
	firstChosenPort = 0x8000
	// maxWaiting is how many requests can wait for the answer of one program. When there
	// are more, those that are older than waitingAge are forgotten.
	maxWaiting = 1024
	waitingAge = time.Minute
	maxAbout   = 1024 // answers about ports that a program has not read
	// share is the part of the clients, and of the requests that wait, that one
	// connection can have, so that it cannot lock out all others.
	share = 4
	// forwardOverhead covers a frame in a queue.
	forwardOverhead = 128
)

// ServeLocal accepts programs on this machine that ask for an AMS port, on ln until
// Close. It closes ln. A program with a port reaches the devices of the router and the
// other programs, and they and every client with a route reach the program. id is the
// NetID of all these programs; it is the same for each call. It fails for a port that
// a device or another program has.
//
// ln is a Unix socket, or a TCP listener on a loopback address: whoever can connect
// needs no route, and can take any free port. The permissions of the socket, or the
// machine, decide who that is. A tunnel or a proxy that ends at ln makes everybody at
// its other end a local program.
//
// Clients that do so are those of [Server.Register], of go-ads with
// client.WithRegistration, and of other implementations for the router of TwinCAT.
//
// What a program holds at the devices of the router ends with its port: symbol handles,
// subscriptions, files, and requests on their way. What it holds at another program is up
// to that one. When that program got a request of the client, the router tells it about
// the end before the address has another owner, with the frame of a notification that came
// back with [adscodec.CodeTargetPortNotFound]. A [Server] releases all of the client then.
//
// When the router closes, it tells each program so before the connection ends. A client
// of go-ads then has the error client.ErrRouterStopped, and a [Server] [ErrRouterStopped].
// A client that was writing at that moment can have client.ErrConnectionLost alone: its own
// write failed before it read the word of the router.
// A program that does not read holds up Close for a second at most.
//
// A program knows its clients by address only. So while one connection uses an address
// at a program, a request from the same address on another connection gets
// [adscodec.CodeBusy]. Two clients on one machine need two addresses:
// client.WithLocalAddr.
//
// An address belongs to its connection until that one ends. When a connection has used a
// quarter of [Limits].Clients at one program, a request from one more address gets
// [adscodec.CodeNoMemory].
//
// It is experimental: see docs/adr/0012.
func (r *Router) ServeLocal(ln net.Listener, id ams.NetID) error {
	if err := localListener(ln.Addr()); err != nil {
		_ = ln.Close()
		return err
	}
	if !r.local(id) {
		_ = ln.Close()
		return fmt.Errorf("ads: router: NetID %s for the programs of this machine: it is zero, another one than before, or that of a device on another machine", id)
	}
	return r.serve(ln, true)
}

func localListener(a net.Addr) error {
	switch a := a.(type) {
	case *net.UnixAddr:
		return nil
	case *net.TCPAddr:
		if a.IP.IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("ads: router: %s is not for the programs of this machine: want a Unix socket, or TCP on a loopback address", a)
}

// program returns who has the address, or nil.
func (h *host) program(addr ams.Addr) *program {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.programLocked(addr)
}

func (h *host) programLocked(addr ams.Addr) *program {
	if h.ports == nil || addr.NetID != h.ports.id {
		return nil
	}
	return h.ports.programs[addr.Port]
}

// control handles a frame that is no AMS command.
func (c *link) control(kind uint16, data []byte) error {
	switch {
	case c.ctx.Err() != nil && kind != transport.KindPortClose:
		return nil
	case c.local.port != nil:
		switch kind {
		case transport.KindPortClose:
			return errGivenBack
		case transport.KindRouterNote:
			return transport.ParseNote(data)
		}
	case (kind == transport.KindPortConnect || kind == transport.KindPortClose) && len(data) == 2:
		port := uint16(data[0]) | uint16(data[1])<<8
		if kind == transport.KindPortClose {
			c.unregister(port)
			return c.tell(kind, make([]byte, 4))
		}
		if c.register(port) == nil {
			return c.tell(kind, make([]byte, 8)) // all zero: refused
		}
		return nil
	case kind == transport.KindNetID:
		return c.tell(kind, c.h.ports.id[:])
	case kind == transport.KindRuntime: // 1 is that of the router of the .NET packages
		return c.tell(kind, []byte{1, 0, 0, 0})
	}
	return fmt.Errorf("%w: frame %#x with %d bytes", transport.ErrFraming, kind, len(data))
}

// tell answers a program about its port. The answer is in the queue of the frames for the
// program: none can overtake it.
func (c *link) tell(kind uint16, b []byte) error {
	if !c.put(outFrame{control: kind, b: b}) {
		return errors.New("the program does not read")
	}
	return nil
}

// register gives a port to a program, 0 for any, and tells it, or returns nil.
func (c *link) register(port uint16) *program {
	h := c.h
	h.mu.Lock()
	defer h.mu.Unlock()
	taken := func(port uint16) bool {
		return h.ports.programs[port] != nil || h.devices[ams.Addr{NetID: h.ports.id, Port: port}] != nil
	}
	reason := ""
	switch {
	case c.ctx.Err() != nil:
		return nil
	case len(h.ports.programs) >= h.cfg.limits.Clients || len(c.local.programs) >= c.most():
		reason = "client limit"
	case port != 0:
		if taken(port) {
			reason = "the port is taken"
		}
	default:
		// One after the other, so that a number comes back as late as possible.
		for range firstChosenPort {
			h.ports.last = max(h.ports.last+1, firstChosenPort)
			if !taken(h.ports.last) {
				port = h.ports.last
				break
			}
		}
		if port == 0 {
			reason = "no port is free"
		}
	}
	addr := ams.Addr{NetID: h.ports.id, Port: port}
	if reason != "" {
		c.refusal(c.eventOf(ProgramRefused, addr, reason))
		return nil
	}
	// Before anybody can send a request to the program.
	if c.tell(transport.KindPortConnect, append(addr.NetID[:], transport.Port(port)...)) != nil {
		return nil // and the next answer fails, too
	}
	p := &program{link: c, addr: addr, waiting: map[uint32]waiting{}, load: map[*link]int{}, clients: map[ams.Addr]*claim{}}
	h.ports.programs[port], c.local.programs[port] = p, p
	h.event(c.eventOf(ProgramRegistered, addr, ""))
	return p
}

func (c *link) unregister(port uint16) {
	for _, d := range c.endProgram(port) {
		d.releaseFiles()
	}
}

// local makes id the NetID of the programs of this machine, and reports whether it is.
func (r *Router) local(id ams.NetID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ports == nil && id != (ams.NetID{}) && r.forwards[id] == nil {
		r.ports = &portMap{id: id, programs: map[uint16]*program{}, last: math.MaxUint16}
	}
	return r.ports != nil && r.ports.id == id && r.forwards[id] == nil
}

// endProgram ends the registration of a port. The caller releases the files of what it
// returns.
func (c *link) endProgram(port uint16) []*conn {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	p := c.local.programs[port]
	if p == nil {
		return nil
	}
	left := c.h.endProgramLocked(p)
	c.h.event(c.eventOf(ClientEnded, p.addr, "the program gave its port back"))
	return left
}

// programAt returns the program of the connection with a port, or nil.
func (c *link) programAt(port uint16) *program {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	return c.local.programs[port]
}

// endProgramLocked ends a registration, and all that the program has at a device. The
// caller releases the files of what it returns.
func (h *host) endProgramLocked(p *program) []*conn {
	p.ended.Store(true)
	delete(h.ports.programs, p.addr.Port)
	delete(p.link.local.programs, p.addr.Port)
	for id, w := range p.waiting {
		if !w.gone() {
			w.link.putRefusal(w.header, w.of())
		}
		unnote(w.uses().waiting, p, id)
	}
	for addr, c := range p.clients {
		unnote(c.uses().claims, p, addr)
	}
	p.waiting, p.load, p.clients = nil, nil, nil
	endPartyLocked(&p.uses)
	left, _ := h.endClientLocked(p.link, p.addr)
	return left
}

// endPartyLocked drops what programs remember about a party that has ended: its requests
// that wait, and its addresses, of which the programs are told. It looks at what the
// party has, and at nothing of the others.
func endPartyLocked(u *uses) {
	for at, ids := range u.waiting {
		for id := range ids {
			at.forget(id)
		}
	}
	for at, addrs := range u.claims {
		for addr := range addrs {
			at.free(addr) // when the program does not read, the address waits for its next client
		}
	}
	u.waiting, u.claims = nil, nil
}

// endLinkLocked ends everybody on a connection that has ended.
func (h *host) endLinkLocked(c *link) []*conn {
	h.at("end")
	var left []*conn
	if c.local != nil {
		for _, p := range c.local.programs {
			left = append(left, h.endProgramLocked(p)...)
		}
	}
	for _, d := range c.conns {
		h.forgetLocked(d)
		left = append(left, d)
	}
	c.conns = nil
	endPartyLocked(&c.uses)
	h.endGuestsLocked(func(g *guest) bool { return g.link == c })
	return left
}

// endClientLocked ends all that a client has on a connection, requests included.
func (h *host) endClientLocked(c *link, client ams.Addr) (left []*conn, some bool) {
	some = h.endGuestsLocked(func(g *guest) bool { return g.link == c && g.client == client })
	for key, d := range c.conns {
		if key.client == client {
			d.ended.Store(true)
			d.cancel()
			h.forgetLocked(d)
			left, some = append(left, d), true
		}
	}
	return left, some
}

func (h *host) forgetLocked(c *conn) {
	delete(c.conns, c.owner)
	h.clients--
}

// roomLocked reports whether there is room for one more client of a device, on the
// connection c. When there is none, it forgets everybody who holds nothing.
func (h *host) roomLocked(c *link) bool {
	room := func() bool { return h.clients < h.cfg.limits.Clients && len(c.conns) < c.most() }
	if room() {
		return true
	}
	for l := range h.links {
		for _, d := range l.conns {
			if d.busy == 0 && d.info().empty() {
				d.cancel()
				h.forgetLocked(d)
			}
		}
	}
	return room()
}

// most is how many clients the connection can have. That to the router of the machine
// has those of all others.
func (c *link) most() int {
	if c.local != nil && c.local.port != nil {
		return c.h.cfg.limits.Clients
	}
	return max(c.h.cfg.limits.Clients/share, 1)
}

// localFrame handles a frame of a connection between programs of one machine.
func (c *link) localFrame(h ams.Header) error {
	answer := h.StateFlags&adscodec.FlagResponse != 0
	if h.StateFlags&adscodec.FlagCommand == 0 {
		c.h.stats.malformed.Add(1)
		return nil
	}
	if c.local.port != nil {
		switch {
		case !answer:
			return c.route(h, nil)
		case h.Command == adscodec.CmdNotification && h.ErrorCode == uint32(adscodec.CodeTargetPortNotFound):
			// A notification that came back: the client gave its port back.
			c.h.release(c, h.Source, "the router does not know its port any more")
		default:
			c.h.stats.malformed.Add(1)
		}
		return nil
	}
	p := c.programAt(h.Source.Port)
	switch {
	case p == nil || h.Source != p.addr:
		c.h.stats.unrouted.Add(1)
		return nil
	case answer:
		return c.forwardAnswer(p, h)
	case h.Command == adscodec.CmdNotification:
		return c.forwardNotification(p, h)
	}
	return c.route(h, p)
}

// forward sends a request on to a program.
func (c *link) forward(h ams.Header, from *program, to *program) error {
	who := party{c, from}
	if from == nil && h.Source.NetID == to.addr.NetID {
		// Only programs of this machine have such an address.
		c.refuseFrame(h, adscodec.CodeAccessDenied)
		return nil
	}
	refuse := func(code adscodec.ReturnCode) error {
		f := answerFrame(h, code, nil)
		f.of = who.of()
		c.send(f)
		return nil
	}
	b, held, err := c.h.wholeFrame(c.t, h)
	defer held.free()
	if err != nil {
		return err
	}
	if b == nil {
		return refuse(adscodec.CodeNoMemory)
	}
	if c.h.cfg.authorizer != nil {
		// The router does not change the frames of a program, so no item can be left out:
		// a sum with a refused item is refused. What the router cannot read is not passed on.
		q, err := takeApart(h, b[ams.HeaderLen:], c.h.cfg.limits.SumItems)
		qs := questionsApart(h, q, err, len(b)-ams.HeaderLen)
		if r := c.rule(qs, nil); r.code != adscodec.CodeOK {
			if qs.malformed {
				c.h.stats.malformed.Add(1)
			}
			return refuse(r.code)
		}
	}
	// All with the mutex: nothing of a client may come to the program after the frame that
	// tells its end, because the address can have a new owner then.
	code, gone := func() (adscodec.ReturnCode, bool) {
		c.h.mu.Lock()
		defer c.h.mu.Unlock()
		if who.gone() {
			return adscodec.CodeOK, true
		}
		c.h.at("program")
		code := to.admit(who, h, b[ams.HeaderLen:])
		if code == adscodec.CodeOK {
			sent := h
			sent.InvokeID = to.next
			sent.Append(b[:0])
			if !to.link.put(outFrame{b: b, reserved: held.pass(), of: to}) {
				to.takeBack(to.next)
				code = adscodec.CodeBusy
			} else {
				to.clients[h.Source].used = true
			}
		}
		return code, false
	}()
	if gone {
		return nil
	}
	switch code {
	case adscodec.CodeOK:
		return nil
	case adscodec.CodeTargetPortNotFound:
		c.refuseFrame(h, code)
		return nil
	}
	return refuse(code)
}

// takeBack forgets a request that did not go to the program. The mutex of the host is
// held, as for the next ones.
func (p *program) takeBack(id uint32) {
	w, _ := p.forget(id)
	if w.header.Command == adscodec.CmdAddNotification {
		w.unsure--
	}
	if !w.used {
		p.drop(w.header.Source)
	}
}

// drop forgets who has an address.
func (p *program) drop(addr ams.Addr) {
	if c := p.clients[addr]; c != nil {
		unnote(c.uses().claims, p, addr)
		delete(p.clients, addr)
	}
}

// forget removes a request that waits.
func (p *program) forget(id uint32) (waiting, bool) {
	w, ok := p.waiting[id]
	if ok {
		delete(p.waiting, id)
		unnote(w.uses().waiting, p, id)
		w.requests--
		if p.load[w.link]--; p.load[w.link] == 0 {
			delete(p.load, w.link)
		}
	}
	return w, ok
}

// free makes an address free for another client. When the program got a request of the
// one before, it is told first: it may keep something for the address, such as a symbol
// handle, a file or a notification, and the router does not know what. As everything for
// the program is in one queue, that is before any request of the next client. It returns
// false when the queue is full.
func (p *program) free(addr ams.Addr) bool {
	if c := p.clients[addr]; (c.used || c.holds()) && !p.link.putRefusal(ams.Header{Source: p.addr, Target: addr, Command: adscodec.CmdNotification}, p) {
		return false
	}
	p.drop(addr)
	return true
}

// claim returns the entry of a client, or why it cannot have one.
func (p *program) claim(who party, addr ams.Addr) (*claim, adscodec.ReturnCode) {
	c := p.clients[addr]
	switch {
	case c != nil && c.party == who:
		return c, adscodec.CodeOK
	case c != nil && (!c.gone() || !p.free(addr)):
		return nil, adscodec.CodeBusy
	case !p.room(who.link) && !p.makeRoom(who.link):
		return nil, adscodec.CodeNoMemory // as a device of the router
	}
	c = &claim{party: who, subs: map[uint32]bool{}}
	p.clients[addr] = c
	note(&who.uses().claims, p, addr)
	return c, adscodec.CodeOK
}

// makeRoom frees the addresses of clients that have ended, of which the program could not
// be told when they did, and reports whether there is room then.
func (p *program) makeRoom(l *link) bool {
	for addr, c := range p.clients {
		if c.gone() {
			p.free(addr)
		}
	}
	return p.room(l)
}

// room reports whether there is room for one more address of a connection. It never makes
// room of a client that is there: the program may have something for each client, such as
// a symbol handle, and the router does not know what. Were an address forgotten while its
// client is there, another connection could take it, and with it what the program has for
// the first one.
func (p *program) room(l *link) bool {
	n := 0
	for _, c := range p.clients {
		if c.link == l {
			n++
		}
	}
	return n < l.most() && len(p.clients) < l.h.cfg.limits.Clients
}

// admit remembers a request to the program, as number p.next.
func (p *program) admit(who party, h ams.Header, body []byte) adscodec.ReturnCode {
	if p.hasEnded() {
		return adscodec.CodeTargetPortNotFound
	}
	now := time.Now()
	full := func() bool { return len(p.waiting) >= maxWaiting || p.load[who.link] >= maxWaiting/share }
	if full() {
		for id, w := range p.waiting {
			if now.Sub(w.since) > waitingAge {
				p.forget(id)
			}
		}
		if full() {
			return adscodec.CodeBusy
		}
	}
	c, code := p.claim(who, h.Source)
	if code != adscodec.CodeOK {
		return code
	}
	w := waiting{claim: c, header: h, since: now}
	switch h.Command {
	case adscodec.CmdAddNotification:
		if len(c.subs) >= who.link.h.cfg.limits.Subscriptions {
			return adscodec.CodeNoMoreHandles
		}
		c.unsure++
	case adscodec.CmdDeleteNotification:
		w.handle, _ = adscodec.ParseHandle(body) // the program refuses another body
	case adscodec.CmdReadWrite:
		if len(body) >= 4 && binary.LittleEndian.Uint32(body) == adscodec.GroupSumAddNotification {
			c.sums = true // its samples are for this client
		}
	}
	c.requests++
	p.load[who.link]++
	for {
		p.next++
		if _, used := p.waiting[p.next]; !used {
			break
		}
	}
	p.waiting[p.next] = w
	note(&who.uses().waiting, p, p.next)
	return adscodec.CodeOK
}

// forwardAnswer gives the answer of a program to who asked, if that one is still there.
func (c *link) forwardAnswer(p *program, h ams.Header) error {
	b, held, err := c.h.wholeFrame(c.t, h)
	defer held.free()
	if err != nil {
		return err
	}
	w, ok := func() (waiting, bool) {
		c.h.mu.Lock()
		defer c.h.mu.Unlock()
		w, ok := p.waiting[h.InvokeID]
		if ok = ok && w.header.Source == h.Target && w.header.Command == h.Command; ok {
			p.forget(h.InvokeID)
			if b != nil {
				w.answered(h, b[ams.HeaderLen:])
			}
		}
		return w, ok
	}()
	if !ok || w.gone() {
		c.h.stats.unrouted.Add(1)
		return nil
	}
	if b != nil {
		h.InvokeID = w.header.InvokeID
		h.Append(b[:0])
	}
	c.pass(b, &held, w.party)
	return nil
}

// answered keeps the account of the notifications.
func (w waiting) answered(h ams.Header, body []byte) {
	code, rest, err := adscodec.SplitResult(body)
	done := h.ErrorCode == 0 && err == nil && code == adscodec.CodeOK
	switch {
	case h.Command == adscodec.CmdAddNotification:
		handle, err := adscodec.ParseHandle(rest)
		if done && err != nil {
			return // whatever that means
		}
		w.unsure--
		if done {
			w.subs[handle] = true
		}
	case h.Command == adscodec.CmdDeleteNotification && (done || code == adscodec.CodeInvalidNotifyHandle):
		delete(w.subs, w.handle)
	}
}

// forwardNotification does the same for samples. When the client is not there, the
// frame goes back with an error, as the router of the .NET packages does.
func (c *link) forwardNotification(p *program, h ams.Header) error {
	b, held, err := c.h.wholeFrame(c.t, h)
	defer held.free()
	if err != nil {
		return err
	}
	who, mine := func() (*claim, bool) {
		c.h.mu.Lock()
		defer c.h.mu.Unlock()
		who := p.clients[h.Target]
		there := who != nil && !who.gone()
		if !there && c.putRefusal(h, p) { // with the mutex: before any request of the next client with this address
			p.drop(h.Target)
		}
		// Without a notification of its own it would get one of the client before, which was on
		// its way when that one ended.
		mine := there && who.holds()
		if mine && b != nil {
			who.invalid(b[ams.HeaderLen:])
		}
		return who, mine
	}()
	if !mine {
		c.h.stats.unrouted.Add(1)
		return nil
	}
	c.pass(b, &held, who.party)
	return nil
}

// invalid takes the notifications out that the program has ended: it says so with one
// sample without data.
func (c *claim) invalid(body []byte) {
	n, err := adscodec.ParseNotification(body, true)
	if err != nil {
		return // the client decides about it
	}
	for s := range n.Samples() {
		if len(s.Data) == 0 {
			delete(c.subs, s.Handle)
		}
	}
}

// pass sends a frame of wholeFrame to somebody else. When there is no room for it, it is
// dropped: the other one does not read.
func (c *link) pass(b []byte, held *lease, to party) {
	if b == nil || !to.link.put(outFrame{b: b, reserved: held.pass(), of: to.of()}) {
		c.h.stats.unrouted.Add(1)
	}
}

// wholeFrame reads a frame to pass on, with its header. It returns nil when the memory
// limit has no room for it. The caller defers free of the lease in every case, and
// passes it on with the frame.
func (h *host) wholeFrame(from transport.Conn, head ams.Header) ([]byte, lease, error) {
	held, ok := h.held(forwardOverhead + ams.HeaderLen + int64(head.Length))
	if !ok {
		return nil, held, nil
	}
	b := head.Append(make([]byte, 0, ams.HeaderLen+int(head.Length)))
	body, err := from.Body()
	if err != nil {
		return nil, held, err
	}
	return append(b, body...), held, nil
}

// put adds a frame to the queue, and takes over its memory. It returns false, and drops
// the frame, when the queue has a quarter of all memory.
func (c *link) put(f outFrame) bool {
	f.counted = true
	c.unsent.Add(1)
	q := &c.queue
	if !q.add(f, int64(c.h.cfg.limits.Memory/4)) {
		c.drop(f)
		return false
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
	if c.ctx.Err() != nil {
		c.drain()
	}
	return true
}

// add puts a frame at the end, unless the queue has more than most bytes then.
func (q *queue) add(f outFrame, most int64) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	ok := len(q.frames) == 0 || q.size+f.reserved <= most
	if f.control != 0 { // also without memory: otherwise a program lost its port for what others do
		if ok = q.about < maxAbout; ok {
			q.about++
		}
	}
	if ok {
		q.frames = append(q.frames, f)
		q.size += f.reserved
	}
	return ok
}

// putRefusal sends a frame back with the error that its target is not there. It returns
// false when there is no room for it.
func (c *link) putRefusal(h ams.Header, of ender) bool {
	held, ok := c.h.held(forwardOverhead)
	defer held.free()
	return ok && c.put(outFrame{b: answerHeader(h, adscodec.CodeTargetPortNotFound, 0), reserved: held.pass(), of: of})
}

// next takes the first frame.
func (q *queue) next() (f outFrame, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.frames) == 0 {
		return f, false
	}
	f = q.frames[0]
	q.frames[0] = outFrame{}
	q.frames = q.frames[1:]
	q.size -= f.reserved
	if f.control != 0 {
		q.about--
	}
	return f, true
}

// ClientInfo is what a client holds at a device.
type ClientInfo struct {
	ConnID uint64
	Remote netip.AddrPort // zero for a program on this machine that uses a Unix socket
	Client ams.Addr
	Device ams.Addr // with port 0 for all of a device on another machine, see [Router.Forward]

	Handles, Subscriptions int
	Files                  int       // open ones, and searches
	Requests               int       // that run now
	LastRequest            time.Time // when it came
}

func (i ClientInfo) empty() bool { return i.Handles+i.Subscriptions+i.Files == 0 }

func (c *conn) info() ClientInfo {
	i := ClientInfo{ConnID: c.id, Remote: c.remote, Client: c.client, Device: c.s.addr, Requests: c.busy, LastRequest: c.last}
	i.Handles, i.Subscriptions = c.handleCount(), c.subCount()
	if f := c.s.servedFiles(); f != nil {
		i.Files = f.openBy(c)
	}
	return i
}

func (c *conn) handleCount() int {
	c.handleMu.Lock()
	defer c.handleMu.Unlock()
	return len(c.handles)
}

func (c *conn) subCount() int {
	c.subMu.Lock()
	defer c.subMu.Unlock()
	return len(c.subs)
}

// openBy returns how many files and listings a client has open.
func (s *served) openBy(c *conn) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.conns[c]; h != nil {
		return len(h.files) + len(h.searches)
	}
	return 0
}

// Clients is [Server.Clients] and [Router.Clients].
func (h *host) Clients() []ClientInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	var list []ClientInfo
	for l := range h.links {
		for _, d := range l.conns {
			list = append(list, d.info())
		}
	}
	for _, f := range h.forwards {
		for _, g := range f.guests {
			list = append(list, ClientInfo{ConnID: g.link.id, Remote: g.link.remote, Client: g.client, Device: ams.Addr{NetID: f.target},
				Handles: g.count[aSymbol], Subscriptions: g.count[aSubscription], Files: g.count[aFile], Requests: g.waiting, LastRequest: g.last})
		}
	}
	slices.SortFunc(list, byConnection)
	return list
}

// byConnection orders the clients of a host: by connection, then by their addresses.
func byConnection(a, b ClientInfo) int {
	if c := cmp.Compare(a.ConnID, b.ConnID); c != 0 {
		return c
	}
	return strings.Compare(a.Client.String()+" "+a.Device.String(), b.Client.String()+" "+b.Device.String())
}

// ReleaseClient is [Server.ReleaseClient] and [Router.ReleaseClient].
func (h *host) ReleaseClient(connID uint64, client ams.Addr) bool {
	of := h.linkOf(connID)
	return of != nil && h.release(of, client, "ReleaseClient")
}

// linkOf returns the connection with a number, or nil.
func (h *host) linkOf(connID uint64) *link {
	h.mu.Lock()
	defer h.mu.Unlock()
	for l := range h.links {
		if l.id == connID {
			return l
		}
	}
	return nil
}

func (h *host) endClient(c *link, client ams.Addr) ([]*conn, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.endClientLocked(c, client)
}

func (h *host) release(c *link, client ams.Addr, reason string) bool {
	left, some := h.endClient(c, client)
	for _, d := range left {
		d.releaseFiles()
	}
	if some {
		h.event(c.eventOf(ClientEnded, client, reason))
	}
	return some
}

// Registration is a [Server] that has a port of the AMS router of this machine.
type Registration struct{ link *link }

// Register connects to the AMS router of this machine and serves there, with the
// address of the server: its NetID has to be that of the router, and the port has to be
// free, or it is [ErrPortRefused]. address is that of client.LocalRouterAddress, or
// where the router listens for programs: a host with a port, or "unix:" and a path.
// ctx limits the registration only.
//
// The router decides who may send requests. So a server with [WithRoute],
// [InsecureAllowAnyClient] or [WithTLS] cannot register. All clients share the one
// connection; what each holds is its own. A router of another vendor does not tell when
// a client is gone: a notification that comes back releases what that client had, and
// for the others see [Server.Clients].
//
// It does not register again when the router stops: see [Registration.Done].
//
// It is experimental, as client.WithRegistration is.
func (s *Server) Register(ctx context.Context, address string) (*Registration, error) {
	fail := func(err error) (*Registration, error) {
		return nil, fmt.Errorf("ads: register %s at %s: %w", s.addr, address, err)
	}
	for _, o := range s.cfg.ofHost {
		if o == "WithRoute" || o == "InsecureAllowAnyClient" || o == "WithTLS" {
			return fail(fmt.Errorf("%w: %s has no effect there: the router decides who may send", ErrDevice, o))
		}
	}
	if s.addr.Port == 0 {
		return fail(fmt.Errorf("%w: it has no port", ErrDevice))
	}
	network := "tcp"
	if path, ok := strings.CutPrefix(address, "unix:"); ok {
		network, address = "unix", path
	}
	nc, err := new(net.Dialer).DialContext(ctx, network, address)
	if err != nil {
		return fail(err)
	}
	r, err := s.registerAt(ctx, nc)
	if err != nil {
		return fail(err)
	}
	return r, nil
}

func (s *Server) canRegister() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.canRegisterLocked()
}

func (s *Server) registerAt(ctx context.Context, nc net.Conn) (*Registration, error) {
	// The router keeps a port for a moment after it was given back, so a server that cannot use
	// one does not ask.
	if err := s.canRegister(); err != nil {
		_ = nc.Close()
		return nil, err
	}
	t, addr, err := transport.Register(ctx, nc, s.addr.Port, s.cfg.limits.frame(), s.cfg.ioTimeout)
	if err != nil {
		return nil, err
	}
	r, err := s.registered(t, addr, remoteAddr(nc))
	if err != nil { // without the mutex: the router may not read
		_ = t.WriteControl(transport.KindPortClose, transport.Port(addr.Port))
		_ = t.Close()
		return nil, err
	}
	return r, nil
}

// registered starts to answer on the connection to the router that gave the port of addr.
func (s *Server) registered(t *transport.TCP, addr ams.Addr, remote netip.AddrPort) (*Registration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if addr != s.addr {
		return nil, fmt.Errorf("%w: the router has the NetID %s", ErrDevice, addr.NetID)
	}
	if err := s.canRegisterLocked(); err != nil {
		return nil, err
	}
	l := newLocal(t)
	l.port, l.over = &addr.Port, make(chan struct{})
	s.nextConn++
	return &Registration{s.linkLocked(&link{id: s.nextConn, remote: remote, t: t, identity: IdentityLocal, local: l})}, nil
}

func (s *Server) canRegisterLocked() error {
	switch {
	case s.joined:
		return errJoined
	case s.closed:
		return ErrClosed
	case len(s.links)+s.shaking >= s.cfg.limits.Connections:
		return errors.New("connection limit")
	}
	return nil
}

// Done returns a channel that is closed when the registration has ended: with Close or
// that of the server, or because the router stopped or the connection was lost.
func (r *Registration) Done() <-chan struct{} { return r.link.local.over }

// Err returns why it ended: [ErrClosed] after Close, [ErrRouterStopped] when the router
// said so, or that of the connection. It is nil until Done.
func (r *Registration) Err() error {
	select {
	case <-r.Done():
		return r.link.local.reason
	default:
		return nil
	}
}

// Close gives the port back, for which it waits a second at most. The server can
// register again. It is safe to call more than once and from multiple goroutines.
func (r *Registration) Close() error {
	r.link.close(ErrClosed)
	<-r.Done()
	return nil
}
