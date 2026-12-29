// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"net"
	"net/netip"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/secure"
)

// MaxLearned is how many routes logins can add.
const MaxLearned = maxLearned

// Learn adds a route as a login does, and reports whether there was room. With connected,
// the handshake that got it has no connection yet, as long as the test likes.
func (s *Server) Learn(id ams.NetID, ip netip.Addr, connected bool) bool {
	r := route{id, ip}
	ok := s.learn(r, 0, secure.Connection{})
	if ok && connected {
		s.settled(r)
	}
	return ok
}

// Allowed reports whether a NetID has a route from an address.
func (s *Server) Allowed(id ams.NetID, ip netip.Addr) bool { return s.allowed(id, ip) }

// FileOwners returns how many clients the server remembers for their files.
func (s *Server) FileOwners() int {
	f := s.servedFiles()
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.conns)
}

// RegisterAt is Register on a connection of the test.
func (s *Server) RegisterAt(ctx context.Context, c net.Conn) (*Registration, error) {
	return s.registerAt(ctx, c)
}

// FilesOfLinks returns the open files and listings that the server counts for all
// connections, and fails when a connection is remembered without any.
func (s *Server) FilesOfLinks() (n [2]int) {
	f := s.servedFiles()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, l := range f.links {
		if l.files+l.searches == 0 {
			panic("a connection without files is remembered")
		}
		n[0] += l.files
		n[1] += l.searches
	}
	return n
}

// FailNextRequest makes the server panic with its mutex held, on the goroutine of the
// connection that has the next request for a device. With closeToo, the Close that
// follows panics as well, once.
func (h *host) FailNextRequest(closeToo bool) {
	if !closeToo {
		h.FailAt("request")
		return
	}
	fail := func(at string) {
		switch at {
		case "request":
			panic("a fault of the test")
		case "close":
			h.probe.Store(nil)
			panic("another fault of the test")
		}
	}
	h.probe.Store(&fail)
}

// FailAt makes the server panic the next time it passes a place: see host.at. The places
// are "request", "close", "end", "program", "forward" and "device answer", with the mutex
// of the server; "command" and "sum", with a request in the hands of its connection;
// "handles", "table" and "subscribe", with the lock of the handles, of the symbols and of
// the subscriptions, the last behind the memory of a subscription; "write", "device read"
// and "device write", on the goroutines that send to a client and that read from and send
// to a device on another machine; and "handshake", on that of a handshake.
func (h *host) FailAt(where string) {
	var fail func(string)
	fail = func(at string) {
		if at == where && h.probe.CompareAndSwap(&fail, nil) {
			panic("a fault of the test")
		}
	}
	h.probe.Store(&fail)
}

// DecisionAddresses returns for how many source addresses the server keeps places for
// decisions.
func (h *host) DecisionAddresses() int {
	h.shareMu.Lock()
	defer h.shareMu.Unlock()
	return len(h.shares)
}
