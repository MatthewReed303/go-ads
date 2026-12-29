// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/events"
	"github.com/otfabric/go-ads/secure"
)

// Operation is the class of a request, as an [Authorizer] decides it.
type Operation int

// The classes of requests.
const (
	// OperationRead is a request that asks for something and writes no value: the state
	// and the information of the device, a value by address, name or handle, the tables
	// of symbols and types, and a handle for a name and its release. A handler of the
	// application for such a request can still do anything.
	OperationRead Operation = iota + 1
	// OperationWrite is a request that can change a value: a write, a request with data
	// to an index group of the application, and a line for the log.
	OperationWrite
	// OperationControl is a WriteControl: the state of the device.
	OperationControl
	// OperationSubscribe is a request for notifications, or the end of some.
	OperationSubscribe
	// OperationFile is a request to the files of a device: see [Server.ServeFiles].
	OperationFile
	// OperationMethod is the call of a method, by its handle.
	OperationMethod
	// OperationRoute is a request to add, remove or switch a route in the table of
	// [Server.ServeRoutes].
	OperationRoute
)

// String returns the name of the class.
func (o Operation) String() string {
	names := [...]string{"?", "read", "write", "control", "subscribe", "file", "method", "route"}
	if o < 1 || int(o) >= len(names) {
		return fmt.Sprintf("Operation(%d)", int(o))
	}
	return names[o]
}

// Identity is how a server knows who is at the other end of a connection. It says what
// the NetID of a source is worth.
type Identity int

// The kinds of identity.
const (
	// IdentityClaimed is ADS over TCP without TLS. The source NetID of a request is what
	// the peer wrote into the frame, and the remote address is a network address. Neither
	// proves anything: both can be forged by who is on the path, or has the address of a
	// route. The protocol has no login.
	IdentityClaimed Identity = iota + 1
	// IdentityVerified is Secure ADS. The peer proved that it has the key of a certificate
	// that the server trusts for the NetID of its router, see [secure.Server]. A request
	// with another source NetID ends the connection. The AMS port of a source, and a NetID
	// behind that router, are still claimed.
	IdentityVerified
	// IdentityTransport is a [PeerConn]: the listener of another transport said which
	// NetID is at the other end. What that is worth is up to the transport: a broker or
	// a serial line proves nothing about an AMS address.
	IdentityTransport
	// IdentityLocal is a connection between a program and the AMS router of its machine:
	// see [Router.ServeLocal] and [Server.Register]. The operating system decided who
	// could open it, and at a router of another vendor that router decides whose requests
	// come over it. ADS itself proves nothing.
	IdentityLocal
)

// String returns the name of the kind.
func (i Identity) String() string {
	names := [...]string{"?", "claimed", "verified", "transport", "local"}
	if i < 1 || int(i) >= len(names) {
		return fmt.Sprintf("Identity(%d)", int(i))
	}
	return names[i]
}

// AccessRequest describes a request for an [Authorizer]. It is a description: changing
// it changes nothing that the server does. It never has the data of the request.
type AccessRequest struct {
	Operation Operation
	ConnID    uint64         // of the connection, as in an [Event]
	Remote    netip.AddrPort // a network address; zero for a PeerConn and a Unix socket
	// Identity says how far Source can be trusted. Only with [IdentityVerified] was its
	// NetID proved; Secure then says by which certificate.
	Identity Identity
	Secure   secure.Connection // zero without Secure ADS
	Source   ams.Addr          // who sent the request, as its frame says
	Target   ams.Addr          // the device, or the program
	// Forwarded is true for a request that a [Router] passes on: to a device on another
	// machine or to a program of this one. The router classes it by what it can read of
	// it: the call of a method is an [OperationWrite] there.
	Forwarded     bool
	InvokeID      uint32
	Command       uint16 // an ADS command; see [adscodec.CommandName]. Of an item of a sum, the command that it stands for
	Group, Offset uint32
	Length        int // bytes of data in the request; of an item, in the request that carries it alone
	// Sum is the index group of the sum command that the request is an item of, and 0
	// for a request of its own. Each item is asked about as if it had been sent alone,
	// with the same InvokeID.
	Sum uint32
}

// Authorizer decides whether a request is carried out: nil allows it, any error refuses
// it. See [WithAuthorizer].
type Authorizer func(ctx context.Context, req AccessRequest) error

// Reasons of a refusal that the server gives in place of an [Authorizer]. They are the
// Reason of an [Event], and no call returns them.
var (
	// ErrDecisionFailed: the authorizer panicked or ended its goroutine.
	ErrDecisionFailed = errors.New("ads: the authorizer did not return")
	// ErrDecisionTimedOut: it did not return in the time of [WithAuthorizerTimeout].
	ErrDecisionTimedOut = errors.New("ads: the authorizer took too long")
	// ErrDecisionEnded: the connection or the server ended while it ran.
	ErrDecisionEnded = errors.New("ads: the connection ended before the authorizer returned")
	// ErrDecisionBusy: the connection has as many authorizers running as one connection
	// may have, or no place came free for it in the time of [WithAuthorizerTimeout].
	ErrDecisionBusy = errors.New("ads: too many authorizers run")
)

// WithAuthorizer sets a function that is asked before a request is carried out or passed
// on. Without one, every client that was let in can do what the protocol offers, as
// before: on plain ADS a route is full access.
//
// It is supplemental: it can only refuse what the server would do, and never lets in a
// connection that has no route or permits what the server refuses on its own. It is asked
// once for a request, after the request was read and found complete, and before any
// effect. A sum command is no request of its own for it: it is asked about every item,
// in order and before the first one is carried out, as if the item had been sent alone
// ([AccessRequest].Sum names the sum). An item that it refuses has the code of the
// refusal in its place in the answer, and the other items are carried out. All items of
// one sum share one place among the decisions and the time of [WithAuthorizerTimeout].
// Requests that the server answers the same for everybody
// are not asked about: a frame that cannot be read, a command that does not exist and a
// device that is not there.
//
// A refusal answers the request with [adscodec.CodeAccessDenied], or with the
// [adscodec.ReturnCode] that the error wraps, and nothing else happens: the connection
// stays. It is an event, [RequestRefused], and counts in [Stats].Unauthorized. The text of
// the error is only in the event.
//
// The function runs on a goroutine of its own, and the connection waits for it: the next
// request of that connection is read when the decision is there. ctx ends with the
// connection, with the server, and after the time of [WithAuthorizerTimeout]. A decision
// that panics, ends its goroutine, or has not returned when ctx ends is a refusal, and
// what it returns later is dropped. Until it returns it keeps one of [Limits].Handlers
// places for decisions. Of these, one source address (for IPv6, one network of 64 bits) has a quarter and one connection an
// eighth, at least one each: a request of a connection that has its share with decisions
// that did not return is refused without asking, and any other request waits for a place
// of its address and of the server, in the order of coming and no longer than the
// decision may take. So a slow authorizer and one client with many connections do not
// take the places of the other clients. [Stats] has AuthorizerBusy and AuthorizerWaited. It may
// call methods of the server, but not Wait.
//
// What the decision can rely on is in the request: see [Identity]. On plain ADS the
// source address is claimed by the peer and proves nothing.
func WithAuthorizer(a Authorizer) Option {
	return func(c *config) { c.authorizer, c.ofHost = a, append(c.ofHost, "WithAuthorizer") }
}

// WithAuthorizerTimeout sets how long a request waits for the [Authorizer]; 5 s by
// default.
func WithAuthorizerTimeout(d time.Duration) Option {
	return func(c *config) { c.authorizerTimeout, c.ofHost = d, append(c.ofHost, "WithAuthorizerTimeout") }
}

// lookups are the index groups of a ReadWrite that asks about a name.
var lookups = []uint32{adscodec.GroupHandleByName, adscodec.GroupValueByName, adscodec.GroupInfoByName, adscodec.GroupInfoByNameEx, adscodec.GroupTypeByName}

func routeGroup(id uint32) bool {
	return id == adscodec.GroupAddRoute || id == adscodec.GroupRemoveRoute || id == adscodec.GroupSwitchRoute
}

// unit is one request as a decision is about it: a request of its own, or one item of a
// sum. Both are classed by [operationOf], so that an item is what it would be alone.
type unit struct {
	command       uint16
	group, offset uint32
	data          []byte // of a Write or a ReadWrite, for what looks only
	length        int    // bytes of data
}

// knows is what the place of a request can tell about it: a device of this server knows
// its handles and handlers, a router that passes a request on only its bytes.
type knows struct {
	files, routes bool                                         // the index groups of files, and of routes, are what they are at a system service
	device        *Server                                      // the device that carries the request out, whose table says what its groups do; nil for a request that is passed on
	method        func(handle uint32) bool                     // the handle is that of a method; nil where nobody can tell
	looks         func(group, offset uint32, data []byte) bool // a ReadWrite that only looks something up; nil without
	reads         func(group uint32) bool                      // a Read of the group is known to read; nil when every Read is
}

// operationOf is the one place that says what a request is.
func operationOf(u unit, k knows) Operation {
	switch u.command {
	case adscodec.CmdReadDeviceInfo, adscodec.CmdReadState:
		return OperationRead
	case adscodec.CmdWriteControl:
		return OperationControl
	case adscodec.CmdAddNotification, adscodec.CmdDeleteNotification:
		return OperationSubscribe
	case adscodec.CmdRead, adscodec.CmdWrite, adscodec.CmdReadWrite:
	default: // a line for the log
		return OperationWrite
	}
	does := Operation(0)
	if k.device != nil {
		does = k.device.does(u.group)
	}
	switch {
	case k.files && fileGroup(u.group), does == OperationFile:
		return OperationFile
	case u.command == adscodec.CmdRead && (k.reads == nil || k.reads(u.group)):
		return OperationRead
	case k.routes && routeGroup(u.group), does == OperationRoute:
		return OperationRoute
	case u.command == adscodec.CmdRead: // of something that nobody knows to read only
	case u.command == adscodec.CmdWrite:
		if u.group == adscodec.GroupReleaseHandle {
			return OperationRead
		}
	case u.group == adscodec.GroupValueByHandle && k.method != nil && k.method(u.offset):
		return OperationMethod
	case slices.Contains(lookups, u.group), k.looks != nil && k.looks(u.group, u.offset, u.data):
		return OperationRead
	}
	return OperationWrite
}

// sumUnits takes a sum command apart into its items, as the commands that they stand
// for. It reads the request as the code that carries it out does.
func sumUnits(r adscodec.ReadWriteRequest) ([]unit, error) {
	units := []unit{} // not nil: a sum without items is still one
	switch r.Group {
	case adscodec.GroupSumRead, adscodec.GroupSumReadEx, adscodec.GroupSumReadEx2:
		n := r.Offset
		if r.Group == adscodec.GroupSumRead && n == 0 { // the form without return codes, see sumRequest
			n = count32(len(r.Data) / 12)
		}
		items, err := adscodec.ParseSumReadRequest(r.Data, n)
		for _, i := range items {
			units = append(units, unit{command: adscodec.CmdRead, group: i.Group, offset: i.Offset, length: alone(adscodec.CmdRead, 0)})
		}
		return units, err
	case adscodec.GroupSumWrite:
		items, err := adscodec.ParseSumWriteRequest(r.Data, r.Offset)
		for _, i := range items {
			units = append(units, unit{adscodec.CmdWrite, i.Group, i.Offset, i.Data, alone(adscodec.CmdWrite, len(i.Data))})
		}
		return units, err
	case adscodec.GroupSumReadWrite:
		items, err := adscodec.ParseSumReadWriteRequest(r.Data, r.Offset)
		for _, i := range items {
			units = append(units, unit{adscodec.CmdReadWrite, i.Group, i.Offset, i.Data, alone(adscodec.CmdReadWrite, len(i.Data))})
		}
		return units, err
	case adscodec.GroupSumAddNotification:
		items, err := adscodec.ParseSumAddNotificationRequest(r.Data, r.Offset)
		for _, i := range items {
			units = append(units, unit{command: adscodec.CmdAddNotification, group: i.Group, offset: i.Offset, length: alone(adscodec.CmdAddNotification, 0)})
		}
		return units, err
	}
	handles, err := adscodec.ParseSumDeleteNotificationRequest(r.Data, r.Offset)
	for range handles {
		units = append(units, unit{command: adscodec.CmdDeleteNotification, length: alone(adscodec.CmdDeleteNotification, 0)})
	}
	return units, err
}

// alone is how many bytes of data the request has that carries an item of a sum alone,
// with data bytes of its own.
func alone(command uint16, data int) int {
	switch command {
	case adscodec.CmdRead:
		return 12
	case adscodec.CmdWrite:
		return 12 + data
	case adscodec.CmdReadWrite:
		return 16 + data
	case adscodec.CmdAddNotification:
		return adscodec.AddNotificationLen
	}
	return 4 // the handle of a notification
}

// about describes one request, or one item of the sum with the index group sum.
func about(h ams.Header, u unit, k knows, sum uint32) AccessRequest {
	return AccessRequest{Operation: operationOf(u, k), Source: h.Source, Target: h.Target, InvokeID: h.InvokeID, Command: u.command, Group: u.group, Offset: u.offset, Length: u.length, Sum: sum}
}

// questions is a request as what an authorizer is asked about it. Each request for a
// device, for a device on another machine or for a program becomes one of these, and
// [link.rule] alone makes the decisions of it: there is no other way from a request to
// what is carried out or passed on when a server has an authorizer.
type questions struct {
	asked []AccessRequest
	// items is true for a sum whose items are asked about each, in the order of the sum.
	items bool
	// code is not CodeOK for a request that cannot be read: nothing is asked, nothing of it
	// is carried out or passed on, and this is its answer.
	code      adscodec.ReturnCode
	malformed bool   // it counts as malformed
	reason    string // for the event of a router
	// Of a sum to a device that cannot be read and could change something: where the
	// event of the change says that it was refused.
	change        bool
	group, offset uint32
}

// unread is the questions of a request that cannot be read.
func unread(err error) questions {
	switch {
	case errors.Is(err, adscodec.ErrMalformed):
		return questions{code: adscodec.CodeInvalidSize, malformed: true}
	case errors.Is(err, errSumItems):
		return questions{code: adscodec.CodeInvalidSize}
	case errors.Is(err, errCommand):
		return questions{code: adscodec.CodeServiceNotSupported, reason: err.Error()}
	}
	return questions{code: adscodec.CodeAccessDenied, reason: err.Error()}
}

// ruling is what was decided about a request.
type ruling struct {
	// code is not CodeOK when nothing of the request is carried out or passed on: it is
	// the answer.
	code adscodec.ReturnCode
	// items has the code of each item of a sum that is carried out or passed on, CodeOK
	// for those that are and another for those that are left out. It is nil without a sum.
	items []adscodec.ReturnCode
	// asked is false when the request was refused without a question.
	asked bool
}

// rule decides about a request, and is the only place that does. One that cannot be
// read, and one that nothing can be asked about, is refused. An item of a sum that is
// refused is left out with leaveOut, which returns false when the sum cannot go on
// without the item: then the sum is refused. Without leaveOut no sum can.
func (c *link) rule(qs questions, leaveOut func(item int, code adscodec.ReturnCode) bool) ruling {
	if qs.code != adscodec.CodeOK {
		return ruling{code: qs.code}
	}
	if len(qs.asked) == 0 {
		return ruling{code: adscodec.CodeAccessDenied}
	}
	codes := c.decide(qs.asked)
	if !qs.items {
		return ruling{code: codes[0], asked: true}
	}
	for i, code := range codes {
		if code != adscodec.CodeOK && (leaveOut == nil || !leaveOut(i, code)) {
			return ruling{code: code, asked: true}
		}
	}
	return ruling{items: codes, asked: true}
}

// questions says what a request to this device is: one request, or for a sum each of its
// items. One that the device cannot read, or that has no such command, has the code
// that the device answers it with.
func (c *conn) questions(h ams.Header, body []byte) questions {
	// The index groups of routes are a route change at a device of this server at any
	// port, and so is every group that its table gives to the service of the routes.
	k := knows{device: c.s, routes: true, method: c.calls, looks: func(group, offset uint32, data []byte) bool {
		return c.s.group(group).onlyLooks(offset, data)
	}}
	u := unit{command: h.Command, length: len(body)}
	var err error
	switch h.Command {
	case adscodec.CmdReadDeviceInfo, adscodec.CmdReadState:
		if len(body) > 0 {
			err = adscodec.ErrMalformed
		}
	case adscodec.CmdWriteControl:
		_, err = adscodec.ParseWriteControlRequest(body)
	case adscodec.CmdAddNotification:
		var r adscodec.AddNotificationRequest
		r, err = adscodec.ParseAddNotificationRequest(body, c.s.cfg.compatible&DotNetAddNotification != 0)
		u.group, u.offset = r.Group, r.Offset
	case adscodec.CmdDeleteNotification:
		_, err = adscodec.ParseHandle(body)
	case adscodec.CmdNotification:
		if c.s.log.handler() == nil {
			err = errCommand
		}
	case adscodec.CmdRead:
		var r adscodec.ReadRequest
		r, err = adscodec.ParseReadRequest(body)
		u.group, u.offset = r.Group, r.Offset
	case adscodec.CmdWrite:
		var r adscodec.WriteRequest
		r, err = adscodec.ParseWriteRequest(body)
		u.group, u.offset, u.data = r.Group, r.Offset, r.Data
	case adscodec.CmdReadWrite:
		var r adscodec.ReadWriteRequest
		if r, err = adscodec.ParseReadWriteRequest(body); err != nil {
			break
		}
		u.group, u.offset, u.data = r.Group, r.Offset, r.Data
		if !sumGroup(r.Group) {
			break
		}
		units, err := sumUnits(r)
		if err == nil && len(units) > c.h.cfg.limits.SumItems {
			err = errSumItems
		}
		if err != nil {
			qs := unread(err)
			qs.change, qs.group, qs.offset = !readsOnly(r.Group), r.Group, r.Offset
			return qs
		}
		items := make([]AccessRequest, len(units))
		for i, u := range units {
			items[i] = about(h, u, k, r.Group)
		}
		return questions{asked: items, items: true}
	default:
		err = errCommand
	}
	if err != nil {
		return unread(err)
	}
	return questions{asked: []AccessRequest{about(h, u, k, 0)}}
}

// calls reports whether a handle of the client is that of a method.
func (c *conn) calls(handle uint32) bool { return c.methodOf(handle) != nil }

// methodOf returns the method that a handle of the client stands for, or nil.
func (c *conn) methodOf(handle uint32) *callee {
	c.handleMu.Lock()
	defer c.handleMu.Unlock()
	return c.handles[handle].method
}

// questionsApart says what a request is that a router passes on, to a device on another
// machine or to a program: the request, or each item of a sum. err is why the router
// could not take it apart; q is what it found otherwise.
func questionsApart(h ams.Header, q *apart, err error, length int) questions {
	if err != nil || q == nil {
		if err == nil {
			err = adscodec.ErrMalformed
		}
		return unread(err)
	}
	// This server carries nothing of it out, and knows of the target only its port: the
	// index groups of files and of routes are those at the system service, where Beckhoff
	// has them, and at any other port they are what the device or the program makes of
	// them, which the router cannot know. A change there is a write.
	k := knows{reads: observedRead}
	k.files = h.Target.Port == adscodec.PortSystemService
	k.routes = k.files
	asked := make([]AccessRequest, len(q.parts))
	for i, p := range q.parts {
		u := unit{command: p.command, group: p.group, offset: p.offset, length: length}
		if q.sum != 0 {
			u.length = alone(p.command, q.slots[i].data)
		}
		asked[i] = about(h, u, k, q.sum)
		asked[i].Forwarded = true
	}
	return questions{asked: asked, items: q.sum != 0}
}

// decision is what an authorizer said about one request.
type decision struct {
	err      error
	returned bool
}

// decide asks the authorizer about each of the requests, in order, and returns the code
// of each: CodeOK for one that is carried out. All of them have one place among the
// decisions and one time limit, so a sum of many items takes what one request takes.
func (c *link) decide(asked []AccessRequest) []adscodec.ReturnCode {
	h := c.h
	codes := make([]adscodec.ReturnCode, len(asked))
	refuse := func(i int, cause Cause, err error) {
		q := asked[i]
		code := adscodec.CodeAccessDenied
		if chosen, ok := errors.AsType[adscodec.ReturnCode](err); ok && cause == CauseAuthorizer && chosen != adscodec.CodeOK {
			code = chosen
		}
		codes[i] = code
		h.stats.unauthorized.Add(1)
		if cause != CauseAuthorizer {
			h.stats.failedDecisions.Add(1)
			h.warn(slogWarn, "authorizer failed", cause, c)
		}
		e := c.requestEvent(RequestRefused, ams.Header{Source: q.Source, Target: q.Target, InvokeID: q.InvokeID, Command: q.Command}, q.Group, q.Offset, code, err.Error())
		e.Cause, e.Operation = cause, q.Operation
		c.refusal(e)
	}
	rest := func(from int, cause Cause, err error) []adscodec.ReturnCode {
		for i := from; i < len(asked); i++ {
			refuse(i, cause, err)
		}
		return codes
	}
	for i := range asked {
		asked[i].ConnID, asked[i].Remote, asked[i].Identity, asked[i].Secure = c.id, c.remote, c.identity, c.secure
	}
	ctx, cancel := context.WithTimeout(c.ctx, h.cfg.authorizerTimeout)
	defer cancel()
	give, ok := c.place(ctx)
	if !ok {
		h.stats.busyDecisions.Add(1)
		return rest(0, CauseAuthorizerFailed, ErrDecisionBusy)
	}
	results := make(chan decision, len(asked)) // has room: nobody may wait for them any more
	if !h.goApplication(sees{c}, func() {
		defer func() {
			give()
			close(results)
		}()
		for _, q := range asked {
			if ctx.Err() != nil { // nobody waits for the others
				return
			}
			results <- h.ask(ctx, q)
		}
	}) {
		give()
		return rest(0, CauseClosed, ErrDecisionEnded)
	}
	for i := range asked {
		var d decision
		select {
		case d = <-results: // not returned after the last one: the authorizer ended its goroutine
		case <-ctx.Done():
		}
		switch {
		case ctx.Err() != nil: // no answer, or one that allows too late
			return rest(i, CauseAuthorizerFailed, whyEnded(c.ctx))
		case !d.returned:
			refuse(i, CauseAuthorizerFailed, ErrDecisionFailed)
		case d.err != nil:
			refuse(i, CauseAuthorizer, d.err)
		}
	}
	return codes
}

// The decisions that run at a time, late ones included, have [Limits].Handlers places.
// Of these, one source (an IPv4 address or an IPv6 network of 64 bits: see events.Source) has
// a quarter and one connection an eighth, at least
// one each, so that who holds many of them with a slow authorizer leaves the others
// theirs.
func (h *host) addressPlaces() int    { return max(1, h.cfg.limits.Handlers/4) }
func (h *host) connectionPlaces() int { return max(1, h.cfg.limits.Handlers/8) }

// quota is the places of one source address.
type quota struct {
	places chan struct{}
	users  int // decisions that hold or wait for one; h.shareMu guards it
}

// place takes a place for a decision of the connection, and returns how to give it back.
// A connection that has its share, with decisions that did not return in time, gets
// none. Otherwise it waits until ctx ends for one of its address, and then for one of the
// server: who waits is served in the order of coming.
func (c *link) place(ctx context.Context) (give func(), ok bool) {
	h := c.h
	if int(c.deciding.Add(1)) > h.connectionPlaces() {
		c.deciding.Add(-1)
		return nil, false
	}
	addr := events.Source(c.remote.Addr()) // the addresses of one IPv6 network are one host
	of := h.shareOf(addr)
	leave := func() {
		c.deciding.Add(-1)
		h.leave(addr, of)
	}
	if !h.waitFor(ctx, of.places) {
		leave()
		return nil, false
	}
	if !h.waitFor(ctx, h.deciding) {
		<-of.places
		leave()
		return nil, false
	}
	return func() {
		<-h.deciding
		<-of.places
		leave()
	}, true
}

// waitFor takes a place, now or when one is free, and returns false when ctx ends first.
func (h *host) waitFor(ctx context.Context, places chan struct{}) bool {
	select {
	case places <- struct{}{}:
		return true
	default:
	}
	h.stats.waitedDecisions.Add(1)
	select {
	case places <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// shareOf returns the places of an address, for one more decision. Connections without
// an address, as those of a PeerConn, are one address.
func (h *host) shareOf(addr netip.Addr) *quota {
	h.shareMu.Lock()
	defer h.shareMu.Unlock()
	of := h.shares[addr]
	if of == nil {
		of = &quota{places: make(chan struct{}, h.addressPlaces())}
		h.shares[addr] = of
	}
	of.users++
	return of
}

// leave forgets the places of an address that nothing uses any more.
func (h *host) leave(addr netip.Addr, of *quota) {
	h.shareMu.Lock()
	defer h.shareMu.Unlock()
	if of.users--; of.users == 0 {
		delete(h.shares, addr)
	}
}

// ask calls the authorizer for one request. One that panics, or ends its goroutine, has not
// returned.
func (h *host) ask(ctx context.Context, q AccessRequest) (d decision) {
	defer func() { h.gone("authorizer", recover(), d.returned) }()
	d.err = h.cfg.authorizer(ctx, q)
	d.returned = true
	return d
}

// whyEnded says why a decision has no time left: its connection ended, or its time.
func whyEnded(conn context.Context) error {
	if conn.Err() != nil {
		return ErrDecisionEnded
	}
	return ErrDecisionTimedOut
}
