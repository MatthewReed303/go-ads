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
	"os"
	"slices"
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
		answer, err := readInfo(conn, true)
		if err != nil {
			if remote(err) != nil { // with TLS 1.3 the router says only now that it does not trust us
				err = fmt.Errorf("%w: %w", secure.ErrRefused, err)
			}
			return err
		}
		switch {
		case answer.error != 0:
			return fmt.Errorf("%w: %w", secure.ErrRefused, secure.Refusal(answer.error))
		case answer.flags&flagAllowed == 0:
			return fmt.Errorf("%w: the router allows no ADS", secure.ErrRefused)
		case answer.login:
			return malformed("an answer has a user or a password")
		}
		about = conn.about(answer)
		return nil
	})
	if err != nil {
		return nil, about, err
	}
	return conn, about, nil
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
	peers  map[ams.NetID]secure.Peer
	roots  *x509.CertPool // nil with fingerprints
	legacy bool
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
	if len(s.Peers) == 0 {
		return nil, fmt.Errorf("%w: nobody may connect without peers", secure.ErrConfig)
	}
	if s.Roots == nil && s.AllowLegacyCommonName {
		return nil, fmt.Errorf("%w: a name is only compared with roots", secure.ErrConfig)
	}
	v := &Server{hello: info{flags: flagResponse, netID: s.NetID, name: name}, peers: map[ams.NetID]secure.Peer{}, legacy: s.AllowLegacyCommonName}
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
	if v.tls, err = settings(s.Certificate, s.TLS13Only, verify); err != nil {
		return nil, err
	}
	v.tls.Certificates = []tls.Certificate{s.Certificate}
	v.tls.ClientAuth = tls.RequireAnyClientCert // VerifyConnection does the rest
	return v, nil
}

// Accept makes the connection on nc within ctx and limit. allowed tells whether the
// router with a Net ID, whose certificate was verified, may send requests. Accept
// closes nc when it fails.
func (s *Server) Accept(ctx context.Context, nc net.Conn, limit time.Duration, allowed func(ams.NetID) bool) (*Conn, secure.Connection, error) {
	conn := newConn(nc, tls.Server, s.tls)
	var about secure.Connection
	err := conn.within(ctx, limit, func(ctx context.Context) error {
		if err := conn.tls.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("TLS: %w", err)
		}
		request, err := readInfo(conn, false)
		answer := s.hello
		if err == nil {
			about = conn.about(request)
			err = s.identify(request, conn.tls.ConnectionState().PeerCertificates)
		}
		switch reason, ok := errors.AsType[secure.Refusal](err); {
		case ok:
			answer.error = uint8(reason)
		case err != nil:
			return err // not an identification: there is nothing to answer
		case !allowed(request.netID):
			err = fmt.Errorf("%w: no route for AMS NetID %s", secure.ErrRefused, request.netID)
		default:
			answer.flags |= flagAllowed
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

// identify decides whether who sent the certificates is who it says.
func (s *Server) identify(request info, chain []*x509.Certificate) error {
	refuse := func(r secure.Refusal, err error) error { return fmt.Errorf("%w: %w: %w", secure.ErrRefused, r, err) }
	if request.login || request.flags&(flagAddRemote|flagForceLogin) != 0 {
		return refuse(secure.RefusedLogin, errors.New("it asks for a route, or has a login"))
	}
	if request.error != 0 || request.flags&flagAllowed != 0 {
		return malformed("a request has the error %d and the flags %#x", request.error, request.flags)
	}
	p, ok := s.peers[request.netID]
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
