// SPDX-License-Identifier: MIT

// Package handshake makes a connection for Secure ADS: TLS, the verification of the
// other side, and what both say about themselves before the first AMS frame. See
// docs/adr/0010.
package handshake

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/secure"
)

// hostname returns the name that a side gives itself.
func hostname(s string) (string, error) {
	if s == "" {
		s, _ = os.Hostname() // it is only told, and can be empty
	}
	return s, checkName(s)
}

// Client makes connections for a client.
type Client struct {
	tls   *tls.Config
	hello info
}

// NewClient checks the settings. host is where the client connects to.
func NewClient(s secure.Client, host string) (*Client, error) {
	name, err := hostname(s.Hostname)
	if err != nil {
		return nil, err
	}
	c := &Client{hello: info{name: name}}
	trusted, roots, legacy, want := slices.Clone(s.Fingerprints), s.Roots, s.AllowLegacyCommonName, cmp.Or(s.Name, host)
	var verify func([]*x509.Certificate) error
	switch {
	case (len(trusted) > 0) == (roots != nil):
		return nil, fmt.Errorf("%w: either the fingerprints of the router or the roots are needed", secure.ErrConfig)
	case roots == nil && (s.Name != "" || legacy):
		return nil, fmt.Errorf("%w: a name is only compared with roots", secure.ErrConfig)
	case roots == nil:
		c.hello.flags = flagSelfSigned
		verify = func(chain []*x509.Certificate) error { return pinned(chain[0], trusted) }
	case want == "":
		return nil, fmt.Errorf("%w: the name of the router is needed", secure.ErrConfig)
	default:
		roots = roots.Clone()
		verify = func(chain []*x509.Certificate) error {
			return certified(chain, roots, x509.ExtKeyUsageServerAuth, want, legacy)
		}
	}
	if c.tls, err = settings(s.Certificate, s.TLS13Only, verify); err != nil {
		return nil, err
	}
	// VerifyConnection does it: the package cannot verify a fingerprint, nor a
	// common name.
	c.tls.InsecureSkipVerify = true
	own := s.Certificate
	// Always this one: without it, a client that has no certificate of a CA that the
	// router names would send none, and the router could only say that one is missing.
	c.tls.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &own, nil }
	return c, nil
}

// Connect makes the connection on nc within ctx and limit, for the Net ID local. It
// closes nc when it fails.
func (c *Client) Connect(ctx context.Context, nc net.Conn, limit time.Duration, local ams.NetID) (*Conn, secure.Connection, error) {
	conn := newConn(nc, tls.Client, c.tls)
	hello := c.hello
	hello.netID = local
	var about secure.Connection
	err := conn.within(ctx, limit, func(ctx context.Context) error {
		if err := conn.tls.HandshakeContext(ctx); err != nil {
			return refusedTLS(err)
		}
		if _, err := conn.Write(hello.append(nil)); err != nil {
			return fmt.Errorf("identification: %w", err)
		}
		var err error
		about, err = conn.answer()
		return err
	})
	if err != nil {
		return nil, about, err
	}
	return conn, about, nil
}

// Outcome is what a failed [Client.Login] means for the device.
type Outcome int

// Outcomes.
const (
	NotSent Outcome = iota // the login was not
	Refused                // the device did nothing
	Unknown
)

// Login makes the connection on nc as Connect does, sends the login with it, and closes
// it. The login is not sent before the certificate of the router was verified.
func (c *Client) Login(ctx context.Context, nc net.Conn, limit time.Duration, local ams.NetID, login secure.Login) (secure.Connection, Outcome, error) {
	conn := newConn(nc, tls.Client, c.tls)
	outcome := NotSent
	var about secure.Connection
	err := conn.within(ctx, limit, func(ctx context.Context) error {
		if c.hello.flags&flagSelfSigned == 0 {
			return fmt.Errorf("%w: a login goes to a router with a known fingerprint only", secure.ErrConfig)
		}
		if err := checkLogin(login); err != nil {
			return err
		}
		if err := conn.tls.HandshakeContext(ctx); err != nil {
			return refusedTLS(err)
		}
		hello := c.hello
		hello.netID = local
		hello.flags |= flagIPAddress | flagIgnoreName | flagAddRemote | flagForceLogin
		b := hello.appendLogin(nil, login)
		n, err := conn.Write(b)
		clear(b)
		if n > 0 || err == nil {
			outcome = Unknown
		}
		if err != nil {
			return fmt.Errorf("identification: %w", err)
		}
		about, err = conn.answer()
		if _, why := errors.AsType[secure.Refusal](err); errors.Is(err, secure.ErrRefused) && (why || remote(err) != nil) {
			outcome = Refused
		}
		return err
	})
	if err == nil {
		_ = conn.Close()
	}
	return about, outcome, err
}

// answer reads what the router says to an identification.
func (c *Conn) answer() (secure.Connection, error) {
	answer, err := readInfo(c, true, nil)
	if err != nil {
		if remote(err) != nil { // with TLS 1.3 the router says only now that it does not trust us
			err = fmt.Errorf("%w: %w", secure.ErrRefused, err)
		}
		return secure.Connection{}, err
	}
	switch {
	case answer.error != 0:
		return secure.Connection{}, fmt.Errorf("%w: %w", secure.ErrRefused, secure.Refusal(answer.error))
	case answer.flags&flagAllowed == 0:
		return secure.Connection{}, fmt.Errorf("%w: the router allows no ADS", secure.ErrRefused)
	case answer.login:
		return secure.Connection{}, malformed("an answer has a user or a password")
	}
	return c.about(answer), nil
}

// remote returns the alert that the other side sent, or nil.
func remote(err error) error {
	if op, ok := errors.AsType[*net.OpError](err); ok && op.Op == "remote error" {
		return op.Err
	}
	return nil
}

// refusedTLS says what a failed handshake of the client means.
func refusedTLS(err error) error {
	alert := remote(err)
	if alert == nil {
		return fmt.Errorf("TLS: %w", err)
	}
	switch alert.Error() {
	case "tls: handshake failure", "tls: protocol version not supported", "tls: insufficient security level":
		return fmt.Errorf("%w: %w", secure.ErrNoCommonTLS, err)
	}
	return fmt.Errorf("%w: %w", secure.ErrRefused, err)
}

// Server makes connections for a server.
type Server struct {
	tls    *tls.Config
	hello  info
	roots  *x509.CertPool // nil with fingerprints
	legacy bool
	login  func(context.Context, secure.LoginRequest) bool // or nil
	failed failures

	mu    sync.Mutex
	peers map[ams.NetID]secure.Peer // more after a login
}

// NewServer checks the settings.
func NewServer(s secure.Server) (*Server, error) {
	name, err := hostname(s.Hostname)
	if err != nil {
		return nil, err
	}
	if s.NetID == (ams.NetID{}) {
		return nil, fmt.Errorf("%w: the Net ID of the server is needed", secure.ErrConfig)
	}
	if len(s.Peers) == 0 && s.Login == nil {
		return nil, fmt.Errorf("%w: nobody may connect without peers", secure.ErrConfig)
	}
	if s.Roots != nil && s.Login != nil {
		return nil, fmt.Errorf("%w: a login is for peers with fingerprints, not with roots", secure.ErrConfig)
	}
	if s.Roots == nil && s.AllowLegacyCommonName {
		return nil, fmt.Errorf("%w: a name is only compared with roots", secure.ErrConfig)
	}
	v := &Server{hello: info{flags: flagResponse, netID: s.NetID, name: name}, peers: map[ams.NetID]secure.Peer{}, legacy: s.AllowLegacyCommonName, login: s.Login}
	var known []secure.Fingerprint
	for _, p := range s.Peers {
		if p.NetID == (ams.NetID{}) || (p.Name != "") != (s.Roots != nil) || (len(p.Fingerprints) > 0) != (s.Roots == nil) {
			return nil, fmt.Errorf("%w: peer %s: it needs a Net ID, and a name with roots or fingerprints without", secure.ErrConfig, p.NetID)
		}
		if _, ok := v.peers[p.NetID]; ok {
			return nil, fmt.Errorf("%w: peer %s is there twice", secure.ErrConfig, p.NetID)
		}
		p.Fingerprints = slices.Clone(p.Fingerprints)
		known = append(known, p.Fingerprints...)
		v.peers[p.NetID] = p
	}
	verify := func(chain []*x509.Certificate) error { return pinned(chain[0], known) }
	if s.Roots != nil {
		v.roots = s.Roots.Clone()
		verify = func(chain []*x509.Certificate) error { // identify verifies the name, once the peer is known
			_, err := signed(chain, v.roots, x509.ExtKeyUsageClientAuth)
			return err
		}
	}
	if s.Login != nil {
		// Who is not known can still have a login: identify decides.
		verify = func(chain []*x509.Certificate) error { return inTime(chain[0]) }
	}
	if v.tls, err = settings(s.Certificate, s.TLS13Only, verify); err != nil {
		return nil, err
	}
	v.tls.Certificates = []tls.Certificate{s.Certificate}
	v.tls.ClientAuth = tls.RequireAnyClientCert // VerifyConnection does the rest
	return v, nil
}

// Accept makes the connection on nc within ctx and limit. allowed tells whether the
// router with a Net ID, whose certificate was verified, may send requests; login is
// true when it gets a route now. Accept closes nc when it fails.
func (s *Server) Accept(ctx context.Context, nc net.Conn, limit time.Duration, allowed func(id ams.NetID, login bool) bool) (*Conn, secure.Connection, error) {
	conn := newConn(nc, tls.Server, s.tls)
	var about secure.Connection
	err := conn.within(ctx, limit, func(ctx context.Context) error {
		if err := conn.tls.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("TLS: %w", err)
		}
		var login *secure.Login
		if s.login != nil {
			login = new(secure.Login)
		}
		request, err := readInfo(conn, false, login)
		answer := s.hello
		entering := request.login || request.flags&(flagAddRemote|flagForceLogin) != 0
		if err == nil {
			about = conn.about(request)
			if entering && login != nil {
				err = s.enter(ctx, request, *login, about.Fingerprint, nc.RemoteAddr())
			} else {
				err = s.identify(request, conn.tls.ConnectionState().PeerCertificates)
			}
		}
		switch reason, ok := errors.AsType[secure.Refusal](err); {
		case ok:
			answer.error = uint8(reason)
		case err != nil:
			return err // not an identification: there is nothing to answer
		case !allowed(request.netID, entering):
			err = fmt.Errorf("%w: no route for AMS NetID %s", secure.ErrRefused, request.netID)
		default:
			answer.flags |= flagAllowed
			if entering {
				s.trust(request.netID, about.Fingerprint)
			}
		}
		if _, failed := conn.Write(answer.append(nil)); err == nil && failed != nil {
			err = fmt.Errorf("identification: %w", failed)
		}
		return err
	})
	if err != nil {
		return nil, about, err
	}
	return conn, about, nil
}

// enter decides about somebody with a login. Its errors do not have it.
func (s *Server) enter(ctx context.Context, request info, login secure.Login, f secure.Fingerprint, remote net.Addr) error {
	if request.error != 0 || request.flags&flagAllowed != 0 || request.netID == (ams.NetID{}) {
		return malformed("a request has the error %d, the flags %#x and the AMS NetID %s", request.error, request.flags, request.netID)
	}
	refuse := func(text string) error { return fmt.Errorf("%w: %w: %s", secure.ErrRefused, secure.RefusedLogin, text) }
	from, _ := netip.ParseAddrPort(remote.String()) // or zero, and then all such have one count
	if login.User() == "" || request.flags&flagAddRemote == 0 {
		return refuse("it has no user, or does not ask for a route")
	}
	at, ok := s.failed.begin(from.Addr())
	if !ok {
		return refuse("too many logins failed")
	}
	if !s.login(ctx, secure.LoginRequest{NetID: request.netID, Fingerprint: f, Remote: from.Addr().Unmap(), Hostname: request.name, Login: login}) {
		return refuse("the application refused it")
	}
	s.failed.forget(from.Addr(), at)
	return nil
}

// trust adds a peer that logged in.
func (s *Server) trust(id ams.NetID, f secure.Fingerprint) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.peers[id]
	p.NetID = id
	if !slices.Contains(p.Fingerprints, f) {
		p.Fingerprints = append(slices.Clip(p.Fingerprints), f)
	}
	s.peers[id] = p
}

const (
	maxFailures = 5 // of an address within failureTime
	failureTime = time.Minute
	maxFailing  = 1024 // addresses that are remembered
)

// failures counts logins that failed, or run, for each address.
type failures struct {
	mu   sync.Mutex
	last map[netip.Addr][]time.Time
}

// begin counts a login, and returns its time, or false when there were too many.
func (f *failures) begin(from netip.Addr) (time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	old := func(t time.Time) bool { return now.Sub(t) >= failureTime }
	if f.last == nil {
		f.last = map[netip.Addr][]time.Time{}
	}
	if _, known := f.last[from]; !known && len(f.last) >= maxFailing {
		maps.DeleteFunc(f.last, func(_ netip.Addr, l []time.Time) bool { return old(l[len(l)-1]) })
		if len(f.last) >= maxFailing {
			return now, false
		}
	}
	l := slices.DeleteFunc(f.last[from], old)
	if len(l) >= maxFailures {
		f.last[from] = l
		return now, false
	}
	f.last[from] = append(l, now)
	return now, true
}

// forget takes one login out that did not fail. Those that failed stay: somebody with a
// valid login must not get more attempts for that of another user.
func (f *failures) forget(from netip.Addr, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.last[from]
	if i := slices.Index(l, at); i >= 0 {
		l = slices.Delete(l, i, i+1)
	}
	if len(l) == 0 {
		delete(f.last, from)
		return
	}
	f.last[from] = l
}

// identify decides whether who sent the certificates is who it says.
func (s *Server) identify(request info, chain []*x509.Certificate) error {
	refuse := func(r secure.Refusal, err error) error { return fmt.Errorf("%w: %w: %w", secure.ErrRefused, r, err) }
	if request.login || request.flags&(flagAddRemote|flagForceLogin) != 0 {
		return refuse(secure.RefusedLogin, errors.New("it asks for a route, or has a login"))
	}
	if request.error != 0 || request.flags&flagAllowed != 0 {
		return malformed("a request has the error %d and the flags %#x", request.error, request.flags)
	}
	s.mu.Lock()
	p, ok := s.peers[request.netID]
	s.mu.Unlock()
	if !ok {
		return refuse(secure.RefusedCertificate, fmt.Errorf("AMS NetID %s is no peer", request.netID))
	}
	if p.Name == "" {
		if err := pinned(chain[0], p.Fingerprints); err != nil {
			return refuse(secure.RefusedCertificate, fmt.Errorf("AMS NetID %s: %w", request.netID, err))
		}
		return nil
	}
	if err := certified(chain, s.roots, x509.ExtKeyUsageClientAuth, p.Name, s.legacy); err != nil {
		return refuse(secure.RefusedName, fmt.Errorf("AMS NetID %s: %w", request.netID, err))
	}
	return nil
}
