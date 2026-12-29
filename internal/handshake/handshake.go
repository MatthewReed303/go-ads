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
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/events"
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
	logins chan struct{} // one for each call of login that has not returned

	// Go starts a call of login on a goroutine that the caller accounts for, and returns
	// false when it does not; nil is a plain goroutine. Panicked is told of a call that
	// panicked; nil is nobody. Set them before the first Accept.
	Go       func(func()) bool
	Panicked func()

	mu      sync.Mutex
	peers   map[ams.NetID]secure.Peer          // as configured
	learned map[ams.NetID][]secure.Fingerprint // of logins, the last one used first
}

const (
	// MaxLogins is how many calls of the login function run at the same time, with those
	// that did not return in time.
	MaxLogins = 8
	// MaxLearned is how many certificates of logins a server keeps for one NetID.
	MaxLearned = 8
)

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
	v := &Server{hello: info{flags: flagResponse, netID: s.NetID, name: name}, peers: map[ams.NetID]secure.Peer{}, learned: map[ams.NetID][]secure.Fingerprint{}, legacy: s.AllowLegacyCommonName, login: s.Login, logins: make(chan struct{}, MaxLogins)}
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

// Asked is what Accept asks about one connection.
type Asked struct {
	// Allowed tells whether the router whose certificate was verified, with the Net ID
	// about.Router, may send requests, or why not; login is true when it gets a route now.
	Allowed func(about secure.Connection, login bool) error
	// Refusing is called, when it is set, with a refusal that the other side is told,
	// before it is: what counts refusals has this one when the other side sees it.
	Refusing func(about secure.Connection, err error)
}

// Accept makes the connection on nc within ctx and limit, and asks about the other side
// what asked has. Accept closes nc when it fails. What it returns about the other side
// is as far as it came: in an error, nothing of it was accepted.
func (s *Server) Accept(ctx context.Context, nc net.Conn, limit time.Duration, asked Asked) (*Conn, secure.Connection, error) {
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
				about.Name, err = s.identify(request, conn.tls.ConnectionState().PeerCertificates)
			}
		}
		switch reason, ok := errors.AsType[secure.Refusal](err); {
		case ok:
			answer.error = uint8(reason)
		case err != nil:
			return err // not an identification: there is nothing to answer
		default:
			if why := asked.Allowed(about, entering); why != nil {
				err = fmt.Errorf("%w: AMS NetID %s: %w", secure.ErrRefused, request.netID, why)
				break
			}
			answer.flags |= flagAllowed
			if entering {
				s.trust(request.netID, about.Fingerprint)
			}
		}
		if err != nil && asked.Refusing != nil {
			asked.Refusing(about, err)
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
	source := events.Source(from.Addr())
	at, ok := s.failed.begin(source)
	if !ok {
		return refuse("too many logins failed")
	}
	if why := s.ask(ctx, secure.LoginRequest{NetID: request.netID, Fingerprint: f, Remote: from.Addr().Unmap(), Hostname: request.name, Login: login}); why != "" {
		return refuse(why)
	}
	s.failed.forget(source, at)
	return nil
}

// LoginTimeout is how long the login function of the application has.
const LoginTimeout = 5 * time.Second

// ask calls the login function of the application, on a goroutine of its own, and
// returns why the login is refused, or nothing. It waits LoginTimeout at most. A call
// that panics, ends its goroutine or returns after that has refused; until it returns,
// it keeps one of MaxLogins places.
func (s *Server) ask(ctx context.Context, r secure.LoginRequest) string {
	// The answer has to reach the peer before the handshake ends: the application has
	// half of what is left of it, and LoginTimeout at most.
	wait := LoginTimeout
	if end, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(end)/2)
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	select {
	case s.logins <- struct{}{}:
	default:
		return "too many logins wait for the application"
	}
	result := make(chan bool, 1)
	call := func() {
		ok, returned := false, false
		defer func() {
			// recover does not tell the end of the goroutine.
			if _ = recover(); !returned && s.Panicked != nil {
				s.Panicked()
			}
			<-s.logins
			result <- ok // has room: nobody may wait for it any more
		}()
		ok = s.login(ctx, r)
		returned = true
	}
	if s.Go == nil {
		go call()
	} else if !s.Go(call) {
		<-s.logins
		return "the server closed"
	}
	select {
	case ok := <-result:
		if ok && ctx.Err() == nil {
			return ""
		}
		return "the application refused it"
	case <-ctx.Done():
		return "the application did not answer in time"
	}
}

// known returns what is configured for a NetID, and the certificates that logins added.
func (s *Server) known(id ams.NetID) (p secure.Peer, ok bool, learned []secure.Fingerprint) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok = s.peers[id]
	return p, ok, slices.Clone(s.learned[id])
}

// trust adds the certificate of a peer that logged in, and makes it the first of its
// NetID. It keeps MaxLearned of them: the one that was used longest ago goes.
func (s *Server) trust(id ams.NetID, f secure.Fingerprint) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := slices.DeleteFunc(s.learned[id], func(known secure.Fingerprint) bool { return known == f })
	l = slices.Insert(l, 0, f)
	s.learned[id] = l[:min(len(l), MaxLearned)]
}

// Forget drops the certificates that logins added for a NetID: its route is gone.
func (s *Server) Forget(id ams.NetID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.learned, id)
}

const (
	maxFailures = 5 // of a source within failureTime
	failureTime = time.Minute
	maxFailing  = 1024 // sources that are remembered
)

// failures counts logins that failed, or run, for each source: see [events.Source].
type failures struct {
	mu   sync.Mutex
	last map[netip.Addr][]time.Time
}

// begin counts a login, and returns its time, or false when there were too many.
//
// With maxFailing sources, a new one takes the place of another: so nobody who fails often
// from many keeps the others out. The one with the fewest logins goes, and of these the one
// whose first is the oldest. So a source that has too many stays refused until its minute is
// over, unless maxFailing sources have as many: who can use more than that at once is not
// held to the limit of each.
func (f *failures) begin(from netip.Addr) (time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	old := func(t time.Time) bool { return now.Sub(t) >= failureTime }
	if f.last == nil {
		f.last = map[netip.Addr][]time.Time{}
	}
	if _, known := f.last[from]; !known && len(f.last) >= maxFailing {
		var least netip.Addr
		var fewest []time.Time
		for source, l := range f.last {
			if l = slices.DeleteFunc(l, old); len(l) == 0 {
				delete(f.last, source)
				continue
			}
			f.last[source] = l
			if fewest == nil || len(l) < len(fewest) || len(l) == len(fewest) && l[0].Before(fewest[0]) {
				least, fewest = source, l
			}
		}
		if len(f.last) >= maxFailing {
			delete(f.last, least)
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

// identify decides whether who sent the certificates is who it says. It returns the name
// that the certificate was verified to have, with roots.
func (s *Server) identify(request info, chain []*x509.Certificate) (string, error) {
	refuse := func(r secure.Refusal, err error) (string, error) {
		return "", fmt.Errorf("%w: %w: %w", secure.ErrRefused, r, err)
	}
	if request.login || request.flags&(flagAddRemote|flagForceLogin) != 0 {
		return refuse(secure.RefusedLogin, errors.New("it asks for a route, or has a login"))
	}
	if request.error != 0 || request.flags&flagAllowed != 0 {
		return "", malformed("a request has the error %d and the flags %#x", request.error, request.flags)
	}
	p, ok, learned := s.known(request.netID)
	if !ok && len(learned) == 0 {
		return refuse(secure.RefusedCertificate, fmt.Errorf("AMS NetID %s is no peer", request.netID))
	}
	if p.Name == "" {
		if err := pinned(chain[0], append(learned, p.Fingerprints...)); err != nil {
			return refuse(secure.RefusedCertificate, fmt.Errorf("AMS NetID %s: %w", request.netID, err))
		}
		if f := secure.FingerprintOf(chain[0]); slices.Contains(learned, f) {
			s.trust(request.netID, f) // used now
		}
		return "", nil
	}
	if err := certified(chain, s.roots, x509.ExtKeyUsageClientAuth, p.Name, s.legacy); err != nil {
		return refuse(secure.RefusedName, fmt.Errorf("AMS NetID %s: %w", request.netID, err))
	}
	return p.Name, nil
}
