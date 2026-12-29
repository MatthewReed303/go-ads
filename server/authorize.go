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
	"github.com/otfabric/go-ads/secure"
)

// Operation is the class of a request, as an [Authorizer] decides it.
type Operation int

// The classes of requests.
const (
	// OperationRead is a request that asks for something and writes no value: the state
	// and the information of the device, a value by address, name or handle, the tables
	// of symbols and types, a handle for a name and its release, a sum of reads, and a
	// sum of requests by name. A handler of the application for such a request can still
	// do anything.
	OperationRead Operation = iota + 1
	// OperationWrite is a request that can change a value: a write, a sum of writes, a
	// request with data to an index group of the application, and a line for the log.
	OperationWrite
	// OperationControl is a WriteControl: the state of the device.
	OperationControl
	// OperationSubscribe is a request for notifications, or the end of some, alone or in
	// a sum.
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
	Command       uint16 // an ADS command; see [adscodec.CommandName]
	Group, Offset uint32 // of a sum: its index group, and the number of items
	Length        int    // bytes of data in the request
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
	// ErrDecisionBusy: as many authorizers run as the server has handlers.
	ErrDecisionBusy = errors.New("ads: too many authorizers run")
)

// WithAuthorizer sets a function that is asked before a request is carried out or passed
// on. Without one, every client that was let in can do what the protocol offers, as
// before: on plain ADS a route is full access.
//
// It is supplemental: it can only refuse what the server would do, and never lets in a
// connection that has no route or permits what the server refuses on its own. It is asked
// once for a request, after the request was read and found complete, and before any
// effect; a sum is one request. Requests that the server answers the same for everybody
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
// places for decisions; when all are taken, requests are refused without asking. It may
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

// classify says what a request to this device is. It returns false for one that the
// device refuses whoever asks: it cannot be read, or has no such command.
func (c *conn) classify(h ams.Header, body []byte) (AccessRequest, bool) {
	q := AccessRequest{Source: h.Source, Target: h.Target, InvokeID: h.InvokeID, Command: h.Command, Length: len(body)}
	files := c.s.servedFiles() != nil
	switch h.Command {
	case adscodec.CmdReadDeviceInfo, adscodec.CmdReadState:
		q.Operation = OperationRead
		return q, len(body) == 0
	case adscodec.CmdWriteControl:
		_, err := adscodec.ParseWriteControlRequest(body)
		q.Operation = OperationControl
		return q, err == nil
	case adscodec.CmdAddNotification:
		r, err := adscodec.ParseAddNotificationRequest(body, c.s.cfg.compatible&DotNetAddNotification != 0)
		q.Operation, q.Group, q.Offset = OperationSubscribe, r.Group, r.Offset
		return q, err == nil
	case adscodec.CmdDeleteNotification:
		_, err := adscodec.ParseHandle(body)
		q.Operation = OperationSubscribe
		return q, err == nil
	case adscodec.CmdNotification:
		q.Operation = OperationWrite
		return q, c.s.log.handler() != nil
	case adscodec.CmdRead:
		r, err := adscodec.ParseReadRequest(body)
		q.Operation, q.Group, q.Offset = OperationRead, r.Group, r.Offset
		if files && fileGroup(r.Group) {
			q.Operation = OperationFile
		}
		return q, err == nil
	case adscodec.CmdWrite:
		r, err := adscodec.ParseWriteRequest(body)
		q.Operation, q.Group, q.Offset = OperationWrite, r.Group, r.Offset
		switch {
		case r.Group == adscodec.GroupReleaseHandle:
			q.Operation = OperationRead
		case files && fileGroup(r.Group):
			q.Operation = OperationFile
		case routeGroup(r.Group):
			q.Operation = OperationRoute
		}
		return q, err == nil
	case adscodec.CmdReadWrite:
	default:
		return q, false
	}
	r, err := adscodec.ParseReadWriteRequest(body)
	if err != nil {
		return q, false
	}
	q.Operation, q.Group, q.Offset = OperationWrite, r.Group, r.Offset
	switch {
	case readsOnly(r.Group):
		q.Operation = OperationRead
	case r.Group == adscodec.GroupSumAddNotification || r.Group == adscodec.GroupSumDeleteNotification:
		q.Operation = OperationSubscribe
	case r.Group == adscodec.GroupSumReadWrite:
		if items, err := adscodec.ParseSumReadWriteRequest(r.Data, r.Offset); err == nil && !slices.ContainsFunc(items, func(i adscodec.ReadWriteRequest) bool { return !slices.Contains(lookups, i.Group) }) {
			q.Operation = OperationRead
		}
	case r.Group == adscodec.GroupSumWrite:
	case r.Group == adscodec.GroupValueByHandle:
		c.handleMu.Lock()
		method := c.handles[r.Offset].method != nil
		c.handleMu.Unlock()
		if method {
			q.Operation = OperationMethod
		}
	case files && fileGroup(r.Group):
		q.Operation = OperationFile
	case routeGroup(r.Group):
		q.Operation = OperationRoute
	case slices.Contains(lookups, r.Group), c.s.group(r.Group).onlyLooks(r.Offset, r.Data):
		q.Operation = OperationRead
	}
	return q, true
}

// classifyApart says what a request is that a router passes on, from what it can read of
// it. q is nil for one that it cannot read.
func classifyApart(h ams.Header, q *apart, length int) AccessRequest {
	r := AccessRequest{Operation: OperationWrite, Source: h.Source, Target: h.Target, Forwarded: true, InvokeID: h.InvokeID, Command: h.Command, Length: length}
	if q == nil {
		return r
	}
	r.Group, r.Offset = q.group, q.offset
	system := h.Target.Port == adscodec.PortSystemService
	only := func(ok func(part) bool) bool {
		return !slices.ContainsFunc(q.parts, func(p part) bool { return !ok(p) })
	}
	switch {
	case h.Command == adscodec.CmdWriteControl:
		r.Operation = OperationControl
	case only(func(p part) bool {
		return p.command == adscodec.CmdAddNotification || p.command == adscodec.CmdDeleteNotification
	}):
		r.Operation = OperationSubscribe
	case system && only(func(p part) bool { return fileGroup(p.group) }):
		r.Operation = OperationFile
	case system && only(func(p part) bool { return routeGroup(p.group) }):
		r.Operation = OperationRoute
	case q.observes(nil):
		r.Operation = OperationRead
	}
	return r
}

// allows asks the authorizer about a request, and reports whether it is carried out.
// For one that is not, it returns the code of the answer, after the event. It waits on
// the goroutine that reads the connection, without a lock.
func (c *link) allows(q AccessRequest) (adscodec.ReturnCode, bool) {
	if c.h.cfg.authorizer == nil {
		return adscodec.CodeOK, true // and nothing is allocated for the question
	}
	return c.decide(q)
}

// decide is allows with an authorizer.
func (c *link) decide(q AccessRequest) (adscodec.ReturnCode, bool) {
	h := c.h
	q.ConnID, q.Remote, q.Identity, q.Secure = c.id, c.remote, c.identity, c.secure
	refuse := func(cause Cause, err error) (adscodec.ReturnCode, bool) {
		code := adscodec.CodeAccessDenied
		if chosen, ok := errors.AsType[adscodec.ReturnCode](err); ok && cause == CauseAuthorizer && chosen != adscodec.CodeOK {
			code = chosen
		}
		h.stats.unauthorized.Add(1)
		if cause != CauseAuthorizer {
			h.stats.failedDecisions.Add(1)
			h.warn(slogWarn, "authorizer failed", cause, c)
		}
		h.event(Event{Kind: RequestRefused, ConnID: c.id, Remote: c.remote, Identity: c.identity, Cause: cause, Reason: err.Error(), Operation: q.Operation,
			Source: q.Source, Target: q.Target, InvokeID: q.InvokeID, Command: q.Command, Group: q.Group, Offset: q.Offset, Code: code})
		return code, false
	}
	select {
	case h.deciding <- struct{}{}:
	default:
		return refuse(CauseAuthorizerFailed, ErrDecisionBusy)
	}
	ctx, cancel := context.WithTimeout(c.ctx, h.cfg.authorizerTimeout)
	defer cancel()
	type decision struct {
		err      error
		returned bool
	}
	result := make(chan decision, 1)
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		<-h.deciding
		return refuse(CauseClosed, ErrDecisionEnded)
	}
	h.goLocked(false, func() {
		var d decision
		defer func() {
			if recover() != nil {
				h.panicked("authorizer")
			}
			<-h.deciding
			result <- d // has room: nobody may wait for it any more
		}()
		d.err = h.cfg.authorizer(ctx, q)
		d.returned = true
	})
	h.mu.Unlock()
	var d decision
	select {
	case d = <-result:
	case <-ctx.Done():
	}
	switch {
	case ctx.Err() != nil: // no answer, or one that allows too late
		return refuse(CauseAuthorizerFailed, whyEnded(c.ctx))
	case !d.returned:
		return refuse(CauseAuthorizerFailed, ErrDecisionFailed)
	case d.err != nil:
		return refuse(CauseAuthorizer, d.err)
	}
	return adscodec.CodeOK, true
}

// whyEnded says why a decision has no time left: its connection ended, or its time.
func whyEnded(conn context.Context) error {
	if conn.Err() != nil {
		return ErrDecisionEnded
	}
	return ErrDecisionTimedOut
}
