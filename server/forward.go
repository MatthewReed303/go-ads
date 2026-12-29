// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/handshake"
	"github.com/otfabric/go-ads/secure"
)

// ErrForwarding reports a [Forwarding] that a [Router] cannot take, or does not have.
var ErrForwarding = errors.New("ads: forwarding")

// Access is what the clients of a [ForwardRule] may do at a device.
type Access int

const (
	// Observe is a restricted set of operations: the state and the information of the
	// device, symbols and types, values by name, handle and address, sums of these, and
	// subscriptions. It is no guarantee that the device stays as it is: handles and
	// subscriptions take up room there, and what a read does is up to the device.
	Observe Access = iota + 1
	// Full is every command, as with a route of the device itself.
	Full
)

// Forwarding is a device on another machine that a [Router] lets clients reach.
type Forwarding struct {
	Target  ams.NetID // of the device
	Address string    // where it is reached: a host, with a port if it is not the usual one
	// Source is the NetID that the router has at the device. The device needs a route for
	// it, with the address of this machine, and sees no other: which client is behind a
	// request is in the events of the router only.
	Source ams.NetID
	Rules  []ForwardRule
	// TLS uses Secure ADS for the connection to the device. It is not end-to-end: the
	// router sees every request in the clear.
	TLS *secure.Client
	// Timeout is how long connecting may take, and how long a request may wait before it is
	// sent; 2 s by default. After that it is not sent, and the client gets
	// [adscodec.CodeHostUnreachable]. It should be shorter than the timeout of the clients:
	// a command must not be sent after its caller has given up.
	Timeout time.Duration
	// Dial opens the connection to the device; that of [net.Dialer] by default.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
}

// ForwardRule says what some clients may do. There is no rule for every client or every
// port. The clients need a route to the router, too, or are programs of its machine.
type ForwardRule struct {
	Clients []ams.NetID
	// Ports are those of the device. [adscodec.PortSystemService] opens its files, its
	// registry and the start of programs.
	Ports  []uint16
	Access Access
	// Groups are index groups that these clients may read and subscribe to as well, with
	// Observe. Whether that changes something is up to the device.
	Groups []uint32
	// SecureOnly refuses clients that did not come with Secure ADS.
	SecureOnly bool
}

const (
	defaultWait = 2 * time.Second
	// retryAfter is how long nobody connects to a device again that could not be reached.
	retryAfter = time.Second
)

// Forward lets clients reach a device on another machine, by the rules in f and by no
// other. The router has one connection to the device, which it opens for the first
// request, and one source port on it for each client. It is one hop: chains of routers are
// not supported.
//
// A client without a rule gets [adscodec.CodeTargetMachineNotFound] for every command, as
// for a device that does not exist, [adscodec.CodeTargetPortNotFound] for a port that its rule does not have,
// and [adscodec.CodeAccessDenied] for a request that it may not send.
//
// The handles of symbols, subscriptions and files that a client gets are numbers of the
// router. They are of no use to another client. When the client ends, the router releases
// at the device what it had.
//
// The router repeats nothing. A request that it did not send gets
// [adscodec.CodeHostUnreachable]. One that it sent and that has no answer gets none: nobody
// knows whether it was carried out. When the connection to the device is lost, no handle of
// before leads anywhere, whatever the device keeps, and each subscription gets a sample
// without data.
//
// It is experimental: see docs/adr/0015. How a TwinCAT router forwards is not published,
// and this does not claim to do the same.
func (r *Router) Forward(f Forwarding) error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("%w to %s: %s", ErrForwarding, f.Target, fmt.Sprintf(format, args...))
	}
	n := &forwarding{h: r.host, target: f.Target, source: f.Source, wait: f.Timeout, dial: f.Dial, last: 0xFFFF}
	if n.wait == 0 {
		n.wait = defaultWait
	}
	if n.dial == nil {
		n.dial = new(net.Dialer).DialContext
	}
	switch {
	case f.Target == ams.NetID{} || f.Source == ams.NetID{}:
		return fail("it needs the NetID of the device, and one for the router")
	case f.Target == f.Source:
		return fail("the router cannot have the NetID of the device")
	case f.Address == "":
		return fail("no address")
	case n.wait < 0:
		return fail("the time to wait is negative")
	}
	var err error
	if n.rules, err = checkRules(f.Rules); err != nil {
		return fail("%v", err)
	}
	port := "48898"
	if f.TLS != nil {
		port = "8016"
	}
	host, _, err := net.SplitHostPort(f.Address)
	if n.address = f.Address; err != nil {
		host = f.Address
		n.address = net.JoinHostPort(host, port)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		n.at = ip.Unmap()
	}
	if f.TLS != nil {
		if n.tls, err = handshake.NewClient(*f.TLS, host); err != nil {
			return fail("%v", err)
		}
	}
	n.reset()
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.closed:
		return ErrClosed
	case r.forwards[f.Target] != nil:
		return fail("there is one already")
	case r.ownLocked(f.Target):
		return fail("the router has a device or programs with this NetID")
	}
	for _, o := range r.forwards {
		if o.source == f.Target || o.target == f.Source {
			return fail("the NetID of the router at %s, or that device, is the same", o.target)
		}
	}
	if r.forwards == nil {
		r.forwards = map[ams.NetID]*forwarding{}
	}
	r.forwards[f.Target] = n
	return nil
}

// ownLocked reports whether a device or the programs of the router have a NetID.
func (h *host) ownLocked(id ams.NetID) bool {
	for a := range h.devices {
		if a.NetID == id {
			return true
		}
	}
	return h.ports != nil && h.ports.id == id
}

// StopForwarding ends what [Router.Forward] began, with the connection to the device.
func (r *Router) StopForwarding(target ams.NetID) error {
	t, err := r.forgetForward(target)
	if t != nil {
		t.end(errors.New("StopForwarding"))
	}
	return err
}

// forgetForward takes the forwarding to a device out, and returns its connection, if it
// has one.
func (r *Router) forgetForward(target ams.NetID) (*trunk, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f := r.forwards[target]
	if f == nil {
		return nil, fmt.Errorf("%w to %s: there is none", ErrForwarding, target)
	}
	delete(r.forwards, target)
	return f.trunk, nil
}

type permission struct {
	access Access
	secure bool
	groups []uint32
}

// checkRules returns the permission of each client at each port.
func checkRules(rules []ForwardRule) (map[ams.NetID]map[uint16]permission, error) {
	all := map[ams.NetID]map[uint16]permission{}
	if len(rules) == 0 {
		return nil, errors.New("no rules")
	}
	for i, r := range rules {
		switch {
		case len(r.Clients) == 0 || len(r.Ports) == 0:
			return nil, fmt.Errorf("rule %d names no client or no port", i)
		case slices.Contains(r.Clients, ams.NetID{}) || slices.Contains(r.Ports, 0):
			return nil, fmt.Errorf("rule %d has an address that is zero", i)
		case r.Access != Observe && r.Access != Full:
			return nil, fmt.Errorf("rule %d does not say what the clients may do", i)
		case r.Access == Full && len(r.Groups) > 0:
			return nil, fmt.Errorf("rule %d has index groups and full access", i)
		case slices.ContainsFunc(r.Groups, sumGroup):
			return nil, fmt.Errorf("rule %d has the index group of a sum: its parts count", i)
		}
		p := permission{r.Access, r.SecureOnly, slices.Clone(r.Groups)}
		for _, id := range r.Clients {
			if all[id] == nil {
				all[id] = map[uint16]permission{}
			}
			for _, port := range r.Ports {
				if _, ok := all[id][port]; ok {
					return nil, fmt.Errorf("two rules for %s at port %d", id, port)
				}
				all[id][port] = p
			}
		}
	}
	return all, nil
}

// permit returns what the client of a request may do, or the code and the reason for a
// refusal.
func (f *forwarding) permit(c *link, h ams.Header) (permission, adscodec.ReturnCode, string) {
	ports := f.rules[h.Source.NetID]
	p, ok := ports[h.Target.Port]
	from := c.remote.Addr()
	switch {
	case ports == nil:
		return p, adscodec.CodeTargetMachineNotFound, "no rule for the client"
	case h.Source.NetID == f.target || from.IsValid() && !from.IsLoopback() && from == f.reachedAt():
		return p, adscodec.CodeTargetMachineNotFound, "it comes from where it would go to"
	case !ok:
		return p, adscodec.CodeTargetPortNotFound, "no rule for the port"
	case p.secure && (c.router == nil || c.peer):
		return p, adscodec.CodeAccessDenied, "not with Secure ADS"
	}
	return p, adscodec.CodeOK, ""
}

func (f *forwarding) reachedAt() netip.Addr {
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	return f.at
}

// forwardingTo returns who forwards to a NetID, or nil.
func (h *host) forwardingTo(id ams.NetID) *forwarding {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.forwards[id]
}

// refusal is an answer of the router itself. The codes of a router are in the AMS header,
// and those of a device behind it.
func refusal(h ams.Header, code adscodec.ReturnCode) outFrame {
	switch code {
	case adscodec.CodeTargetMachineNotFound, adscodec.CodeTargetPortNotFound, adscodec.CodeHostUnreachable:
		return outFrame{b: answerHeader(h, code, 0)}
	}
	return answerFrame(h, code, nil)
}

const notYours = "a handle of another client"

func (c *link) refused(h ams.Header, code adscodec.ReturnCode, reason string) {
	c.refusal(Event{Kind: ForwardRefused, Reason: reason, Source: h.Source, Target: h.Target, InvokeID: h.InvokeID, Command: h.Command, Code: code})
}

// admit is admitLocked with the mutex of the host.
func (f *forwarding) admit(who party, h ams.Header, q *apart, b []byte, reserved int64) adscodec.ReturnCode {
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	return f.admitLocked(who, h, q, b, reserved)
}

// forwardOut sends a request on to a device on another machine.
func (c *link) forwardOut(f *forwarding, h ams.Header, from *program) error {
	who := party{c, from}
	refuse := func(code adscodec.ReturnCode, reason string) error {
		if reason != "" {
			c.refused(h, code, reason)
		}
		// A notification has no answer. Where a NetID that nobody has gets one, this one
		// does too, or a client without a rule could tell the two apart: see link.route.
		if nobody := code == adscodec.CodeTargetMachineNotFound; nobody || h.Command != adscodec.CmdNotification {
			o := refusal(h, code)
			o.of = who.of()
			c.send(o)
		}
		return nil
	}
	p, code, reason := f.permit(c, h)
	if code != adscodec.CodeOK {
		return refuse(code, reason)
	}
	b, reserved, err := c.h.wholeFrame(c.t, h)
	if err != nil {
		return err
	}
	if b == nil {
		return refuse(adscodec.CodeNoMemory, "")
	}
	drop := func(code adscodec.ReturnCode, reason string) error {
		c.h.memory.Add(-reserved)
		return refuse(code, reason)
	}
	q, err := takeApart(h, b[ams.HeaderLen:], c.h.cfg.limits.SumItems)
	switch {
	case errors.Is(err, adscodec.ErrMalformed):
		c.h.stats.malformed.Add(1)
		return drop(adscodec.CodeInvalidSize, "")
	case errors.Is(err, errSumItems):
		return drop(adscodec.CodeInvalidSize, "")
	case errors.Is(err, errCommand):
		return drop(adscodec.CodeServiceNotSupported, err.Error())
	case err != nil:
		return drop(adscodec.CodeAccessDenied, err.Error())
	case p.access == Observe && !q.observes(p.groups):
		return drop(adscodec.CodeAccessDenied, "more than the client may do")
	}
	if c.h.cfg.authorizer != nil {
		if code, ok := c.allowsApart(h, q, len(b)-ams.HeaderLen, true); !ok {
			return drop(code, "")
		}
	}
	if code = f.admit(who, h, q, b, reserved); code != adscodec.CodeOK {
		reason = ""
		if code == adscodec.CodeAccessDenied {
			reason = notYours
		}
		return drop(code, reason)
	}
	return nil
}
