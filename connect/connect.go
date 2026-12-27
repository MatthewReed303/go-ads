// SPDX-License-Identifier: MIT

// Package connect reaches a TwinCAT device by its network address alone. It asks for the
// AMS NetID, connects, and reads the state of the device. When the device has no route
// for this client yet, it can add one:
//
//	c, err := connect.Dial(ctx, "192.0.2.10", connect.Options{})
//	if err != nil {
//		return err
//	}
//	defer c.Client.Close()
//	plc := c.Client.Device(ams.Addr{NetID: c.NetID, Port: 851})
//
// It adds nothing unless [Options].Route says so. It only joins what the packages
// discovery and client have, and uses no other way when one fails.
//
// The answer that has the NetID is a UDP datagram that nothing authenticates: whoever can
// answer in the place of the device decides where a password goes. Use [Options].NetID to
// refuse another device, and Secure ADS where that is not enough: the first route for it
// is added with [client.RegisterSecure], which this package never does by itself.
//
// It is experimental: see docs/adr/0012.
package connect

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/discovery"
	"github.com/otfabric/go-ads/internal/transport"
)

// ErrRouteMissing reports that the device ended the connection or stayed silent before
// its first answer. A route that is missing is the likely reason, and not the only one: a
// device that is starting, or a firewall, can do the same.
var ErrRouteMissing = errors.New("ads: the device has probably no route for this client")

// Options are the settings of [Dial]. The zero value changes nothing on the device.
type Options struct {
	// NetID is that of the device that is meant. Another one ends Dial with
	// [client.ErrOtherDevice], before anything is sent that changes a device. With it and
	// without Route, no datagram is sent. The default is what the device says.
	NetID ams.NetID

	// Route, when it is not nil, is added when the device seems to have none for this
	// client; see [discovery.AddRoute]. NetID and Address have to be those of this client,
	// and are filled in when they are empty. The password is sent in clear: without
	// [discovery.InsecureSendPasswordInClear] in Discovery, nothing is sent.
	Route *discovery.Route

	Client    []client.Option
	Discovery []discovery.Option
	// DiscoveryAddress is where the datagrams go, a host with an optional UDP port. The
	// default is the host of the address.
	DiscoveryAddress string
}

// Connection is what [Dial] made.
type Connection struct {
	Client     *client.Client // the caller closes it
	NetID      ams.NetID      // of the device
	State      adscodec.DeviceState
	RouteAdded bool // by this Dial
}

// Stage is a part of [Dial].
type Stage int

// Stages, in their order.
const (
	StageIdentify  Stage = iota + 1 // ask for the NetID
	StageConnect                    // connect, and read the state
	StageRoute                      // add the route
	StageReconnect                  // connect again, with the route
)

// String says what the stage does.
func (s Stage) String() string {
	names := [...]string{"?", "identify the device", "connect", "add the route", "connect after the route was added"}
	if s < 1 || int(s) >= len(names) {
		return fmt.Sprintf("Stage(%d)", int(s))
	}
	return names[s]
}

// RouteState is what is known about the route of [Options].
type RouteState int

// Route states.
const (
	RouteNotAdded RouteState = iota // nothing was sent, or the device refused
	RouteAdded                      // the device said so; it stays there
	RouteUnknown                    // the request was sent and has no valid answer
)

// String returns "not added", "added" or "unknown".
func (s RouteState) String() string {
	switch s {
	case RouteNotAdded:
		return "not added"
	case RouteAdded:
		return "added"
	}
	return "unknown"
}

// Error is every error of [Dial]. Adding the route and connecting are two things: Stage
// says which one failed, and Route what is known about the route after that.
type Error struct {
	Address string
	Stage   Stage
	Route   RouteState
	Err     error
}

func (e *Error) Error() string {
	return fmt.Sprintf("ads: %s: %s: route %s: %v", e.Address, e.Stage, e.Route, e.Err)
}

// Unwrap returns Err.
func (e *Error) Unwrap() error { return e.Err }

// Dial connects to the device at address, a host with an optional TCP port.
//
// When the connection ends before the first answer, or no answer comes, the error
// matches [ErrRouteMissing]. With a Route, Dial then adds it, once, and connects once
// more. Every other failure ends it at once: a certificate that is not trusted, a refusal,
// another NetID, or an answer that cannot be read.
//
// A route that was added stays there when connecting fails after that. Dial does not
// remove it: it could be one that somebody else needs.
func Dial(ctx context.Context, address string, o Options) (*Connection, error) {
	fail := func(stage Stage, route RouteState, err error) (*Connection, error) {
		return nil, &Error{address, stage, route, err}
	}
	where := o.DiscoveryAddress
	if where == "" {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			host = address
		}
		where = host
	}
	id := o.NetID
	identify := func() error {
		d, err := discovery.Identify(ctx, where, o.Discovery...)
		if err != nil {
			return err
		}
		if id != (ams.NetID{}) && d.Addr.NetID != id {
			return fmt.Errorf("%w: it is %s, not %s", client.ErrOtherDevice, d.Addr.NetID, id)
		}
		id = d.Addr.NetID
		return nil
	}
	if id == (ams.NetID{}) {
		if err := identify(); err != nil {
			return fail(StageIdentify, RouteNotAdded, err)
		}
	}
	c, local, err := try(ctx, address, id, o.Client)
	if err == nil {
		return c, nil
	}
	if o.Route == nil || !errors.Is(err, ErrRouteMissing) {
		return fail(StageConnect, RouteNotAdded, err)
	}
	// What was said about the NetID before is not good enough to change a device.
	if err := identify(); err != nil {
		return fail(StageIdentify, RouteNotAdded, err)
	}
	r := *o.Route
	if r.NetID == (ams.NetID{}) {
		r.NetID = local.NetID
	}
	if r.NetID != local.NetID {
		return fail(StageRoute, RouteNotAdded, fmt.Errorf("%w: the route is for %s, and this client is %s", client.ErrNotSent, r.NetID, local.NetID))
	}
	if r.Address == "" {
		if r.Address, err = localAddress(ctx, address); err != nil {
			return fail(StageRoute, RouteNotAdded, fmt.Errorf("%w: %w", client.ErrNotSent, err))
		}
	}
	if err := discovery.AddRoute(ctx, where, r, o.Discovery...); err != nil {
		state := RouteNotAdded
		if errors.Is(err, discovery.ErrOutcomeUnknown) {
			state = RouteUnknown
		}
		return fail(StageRoute, state, err)
	}
	if c, _, err = try(ctx, address, id, o.Client); err != nil {
		return fail(StageReconnect, RouteAdded, err)
	}
	c.RouteAdded = true
	return c, nil
}

// try connects and reads the state of the device. local is the address of the client,
// also when the device gave no answer.
func try(ctx context.Context, address string, id ams.NetID, opts []client.Option) (*Connection, ams.Addr, error) {
	c, err := client.Dial(ctx, address, opts...)
	if err != nil {
		return nil, ams.Addr{}, err
	}
	state, err := c.SystemService(id).Device().State(ctx)
	if err == nil {
		return &Connection{Client: c, NetID: id, State: state}, c.LocalAddr(), nil
	}
	s := c.Stats()
	nothing := s.Answers+s.Notifications+s.Malformed+s.Unmatched == 0 && !errors.Is(err, transport.ErrFraming) && !errors.Is(err, io.ErrUnexpectedEOF)
	_ = c.Close()
	switch {
	case errors.Is(err, adscodec.CodeTargetMachineNotFound):
		err = fmt.Errorf("%w: the router does not know %s: %w", client.ErrOtherDevice, id, err)
	case nothing && ctx.Err() == nil && (errors.Is(err, client.ErrConnectionLost) || errors.Is(err, client.ErrTimeout)):
		err = fmt.Errorf("%w: %w", ErrRouteMissing, err)
	}
	return nil, c.LocalAddr(), err
}

// localAddress returns the address that this machine has on the way to another one.
// Nothing is sent for that.
func localAddress(ctx context.Context, address string) (string, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	conn, err := new(net.Dialer).DialContext(ctx, "udp4", net.JoinHostPort(host, client.DefaultPort))
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	local, err := netip.ParseAddrPort(conn.LocalAddr().String())
	return local.Addr().String(), err
}
