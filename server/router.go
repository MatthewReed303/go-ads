// SPDX-License-Identifier: MIT

package server

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/otfabric/go-ads/ams"
)

// errJoined reports use of the network side of a server that is in a router.
var errJoined = errors.New("ads: the server is in a Router, which has the connections")

// ErrDevice reports a [Server] that a [Router] cannot take, or does not have.
var ErrDevice = errors.New("ads: device")

// Router serves several devices behind one address, as an AMS router does: a
// request goes to the device with its target NetID and port. A client that asks
// for another NetID gets [adscodec.CodeTargetMachineNotFound], and for another
// port on a known one [adscodec.CodeTargetPortNotFound].
//
// The routes, the limits and the events are those of the router, for all its
// devices together. A route lets a client reach every one of them.
//
// Programs on this machine can register at it, see [Router.ServeLocal].
//
// Devices on other machines are reached only by a rule, see [Router.Forward].
//
// It is not a complete AMS router: it has no device on port 1.
type Router struct{ *host }

// NewRouter returns a router without devices. It takes [WithRoute],
// [InsecureAllowAnyClient], [WithTLS], [WithLimits], [WithFrameTimeout] and
// [WithEvents]. The other options are for a device, and an error here.
func NewRouter(opts ...Option) (*Router, error) {
	h, err := newHost(opts)
	if err != nil {
		return nil, err
	}
	if len(h.cfg.ofDevice) > 0 {
		_ = (&Router{h}).Close()
		return nil, fmt.Errorf("ads: router: %s: give it to the device", strings.Join(h.cfg.ofDevice, ", "))
	}
	return &Router{h}, nil
}

// Add makes s one of the devices. It may be called while the router serves. s
// must not have served, nor have options that are for the router: those would
// have no effect. An address can be there once.
//
// A server is in one router at a time.
func (r *Router) Add(s *Server) error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("%w %s: %s", ErrDevice, s.addr, fmt.Sprintf(format, args...))
	}
	if len(s.cfg.ofHost) > 0 {
		return fail("%s: give it to the router", strings.Join(s.cfg.ofHost, ", "))
	}
	s.replacing.Lock() // a program has to fit the frames of the router
	defer s.replacing.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.closed:
		return ErrClosed
	case r.programLocked(s.addr) != nil:
		return fail("a program is registered with this address")
	case r.devices[s.addr] != nil:
		return fail("the router has a device with this address")
	case r.forwards[s.addr.NetID] != nil:
		return fail("the router forwards to this NetID")
	}
	if err := s.join(r.cfg.limits.FrameData); err != nil {
		return fail("%v", err)
	}
	r.devices[s.addr] = s
	s.router.Store(r.host)
	return nil
}

// join takes the server away from its own network side.
func (s *Server) join(frame int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.joined:
		return errJoined
	case s.closed, s.nextConn > 0, len(s.listeners) > 0:
		return errors.New("it has served or was closed")
	}
	t := &s.table
	t.mu.Lock()
	defer t.mu.Unlock()
	largest := max(len(t.upload), len(t.typeServed))
	for _, e := range t.entries {
		largest = max(largest, int(e.Size))
	}
	if largest > frame/2 {
		return fmt.Errorf("a symbol or a table has %d bytes, too large for a frame of the router", largest)
	}
	t.frame, s.joined = frame, true
	return nil
}

// Remove takes a device out of the router. Requests to it get
// [adscodec.CodeTargetPortNotFound] or [adscodec.CodeTargetMachineNotFound] from
// then on. Its handles and subscriptions end, and each subscription gets one
// sample without data, which tells the client. A handler that runs goes on, and
// its request is answered.
//
// The server can be added again, here or elsewhere. It keeps its symbols.
func (r *Router) Remove(addr ams.Addr) error {
	left, err := r.remove(addr)
	for _, c := range left {
		c.releaseFiles()
	}
	return err
}

// remove is Remove, but for the files that the clients of the device had open: the
// caller releases those of what it returns.
func (r *Router) remove(addr ams.Addr) (left []*conn, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.devices[addr]
	if s == nil {
		return nil, fmt.Errorf("%w %s: the router does not have it", ErrDevice, addr)
	}
	delete(r.devices, addr)
	for l := range r.links {
		for key, c := range l.conns {
			if key.s == s {
				r.forgetLocked(c)
				close(c.gone)
				c.settledLocked()
				left = append(left, c)
			}
		}
	}
	s.router.Store(nil)
	s.left()
	return left, nil
}

// left notes that the server is in no router any more.
func (s *Server) left() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.joined = false
}

// Devices returns the addresses of the devices, sorted.
func (r *Router) Devices() []ams.Addr {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.SortedFunc(maps.Keys(r.devices), func(a, b ams.Addr) int { return strings.Compare(a.String(), b.String()) })
}
