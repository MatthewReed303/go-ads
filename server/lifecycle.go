// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"net"

	"github.com/otfabric/go-ads/ams"
)

// The network side of a server and of a router is the same. Its methods are written out
// for both, so that each has them in its own documentation.

// ListenAndServe listens on a TCP address and serves until Close, which makes
// it return [ErrClosed]. With an empty address it listens on [DefaultAddress],
// or [DefaultSecureAddress] with [WithTLS].
// An address without a host, such as ":48898", means every interface.
func (s *Server) ListenAndServe(address string) error { return s.host.ListenAndServe(address) }

// Serve accepts connections on ln until Close, or until ln fails for good. It
// closes ln.
func (s *Server) Serve(ln net.Listener) error { return s.host.Serve(ln) }

// Close stops listening and closes every connection at once. It does not wait for
// handlers, the authorizer, the event function or the logger, so that they may call it;
// Done and Wait do. What a handler returns after Close is not sent, but still
// reported as an event. Shutdown is the orderly end.
//
// Close is safe to call more than once and from multiple goroutines.
func (s *Server) Close() error { return s.host.Close() }

// Shutdown ends the server in order: it stops listening and takes no new connection, lets
// the requests that have begun get their answers, and then closes each connection and
// does what Close does. A request that comes while it waits is answered with
// [adscodec.CodeTargetPortNotFound] and not carried out. Subscriptions end with their
// connection, without a last sample.
//
// A request has begun when the server has read its header. It is over when its answer was
// written to the connection, or dropped; one that a router passed on, when the answer of
// the device or the program came back. Shutdown waits for that until ctx ends, and for
// nothing else: not for a handler that goes on after its request got the answer that it
// took too long, and not for the event function or the logger, which Wait is for. When
// ctx ends first, it closes what is left as Close does and returns the error of ctx; the
// requests that ran then get no answer.
//
// Shutdown is safe to call more than once and from multiple goroutines, and together
// with Close, which wins. A handler must not call it, and no function that a listener
// waits for when it closes: it would wait for itself.
func (s *Server) Shutdown(ctx context.Context) error { return s.host.Shutdown(ctx) }

// Done returns a channel that is closed when the server is closed and the last
// handler and event call returned.
func (s *Server) Done() <-chan struct{} { return s.host.Done() }

// Wait waits for Done or the end of ctx. A handler must not call it:
// it would wait for itself.
func (s *Server) Wait(ctx context.Context) error { return s.host.Wait(ctx) }

// Stats returns the counters. They stay readable after Close.
func (s *Server) Stats() Stats { return s.host.Stats() }

// Clients returns who used a device and what they hold, sorted by connection and
// address. A client is an AMS address on one connection; several can share one. When
// there are as many as [Limits].Clients, those that hold nothing are not in it any more.
func (s *Server) Clients() []ClientInfo { return s.host.Clients() }

// ReleaseClient ends all that a client holds on a connection, as if the connection of
// that client alone had ended: symbol handles, subscriptions, files, and the requests that
// run, which get no answer. It reports whether there was anything of the client. The
// client can go on, and is not told.
//
// It is for a server at the router of another vendor, see [Server.Register]: that one
// does not say when a client crashed. A client that only listens to notifications sends
// nothing either, so silence proves nothing.
func (s *Server) ReleaseClient(connID uint64, client ams.Addr) bool {
	return s.host.ReleaseClient(connID, client)
}

// ListenAndServe is as [Server.ListenAndServe], for the router and all its devices.
func (r *Router) ListenAndServe(address string) error { return r.host.ListenAndServe(address) }

// Serve is as [Server.Serve], for the router and all its devices.
func (r *Router) Serve(ln net.Listener) error { return r.host.Serve(ln) }

// Close is as [Server.Close], for the router and all its devices.
func (r *Router) Close() error { return r.host.Close() }

// Shutdown is as [Server.Shutdown], for the router and all its devices.
func (r *Router) Shutdown(ctx context.Context) error { return r.host.Shutdown(ctx) }

// Done is as [Server.Done], for the router and all its devices.
func (r *Router) Done() <-chan struct{} { return r.host.Done() }

// Wait is as [Server.Wait], for the router and all its devices.
func (r *Router) Wait(ctx context.Context) error { return r.host.Wait(ctx) }

// Stats is as [Server.Stats], for the router and all its devices.
func (r *Router) Stats() Stats { return r.host.Stats() }

// Clients is as [Server.Clients], for the router and all its devices.
func (r *Router) Clients() []ClientInfo { return r.host.Clients() }

// ReleaseClient is as [Server.ReleaseClient], for the router and all its devices.
func (r *Router) ReleaseClient(connID uint64, client ams.Addr) bool {
	return r.host.ReleaseClient(connID, client)
}
