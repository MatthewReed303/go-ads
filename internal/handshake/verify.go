// SPDX-License-Identifier: MIT

package handshake

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/asn1"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/otfabric/go-ads/secure"
)

func untrusted(format string, args ...any) error {
	return fmt.Errorf("%w: %w", secure.ErrUntrusted, fmt.Errorf(format, args...))
}

// pinned verifies a certificate by its fingerprint.
func pinned(c *x509.Certificate, trusted []secure.Fingerprint) error {
	if f := secure.FingerprintOf(c); !slices.Contains(trusted, f) {
		return untrusted("it has the fingerprint %s", f)
	}
	if now := time.Now(); now.Before(c.NotBefore) || now.After(c.NotAfter) {
		return untrusted("it is valid from %s to %s", c.NotBefore.Format(time.DateOnly), c.NotAfter.Format(time.DateOnly))
	}
	return nil
}

// signed verifies the chain of a certificate, and what it is for.
func signed(chain []*x509.Certificate, roots *x509.CertPool, usage x509.ExtKeyUsage) error {
	between := x509.NewCertPool()
	for _, c := range chain[1:] {
		between.AddCert(c)
	}
	if _, err := chain[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: between, KeyUsages: []x509.ExtKeyUsage{usage}}); err != nil {
		return untrusted("%w", err)
	}
	return nil
}

var subjectAltName = asn1.ObjectIdentifier{2, 5, 29, 17}

// named verifies that a certificate has a name. legacy allows the common name when
// the certificate has no alternative names at all.
func named(c *x509.Certificate, name string, legacy bool) error {
	for _, e := range c.Extensions {
		legacy = legacy && !e.Id.Equal(subjectAltName)
	}
	if !legacy {
		if err := c.VerifyHostname(name); err != nil {
			return untrusted("%w", err)
		}
		return nil
	}
	a, errA := netip.ParseAddr(name)
	b, errB := netip.ParseAddr(c.Subject.CommonName)
	if errA == nil && errB == nil && a.Unmap() == b.Unmap() || errA != nil && strings.EqualFold(name, c.Subject.CommonName) {
		return nil
	}
	return untrusted("it has the common name %q and no other, not %q", c.Subject.CommonName, name)
}

// settings are what both sides have in common. Verification is ours: verify is
// called for every connection, and there are no sessions to resume.
func settings(own tls.Certificate, only13 bool, verify func([]*x509.Certificate) error) (*tls.Config, error) {
	if len(own.Certificate) == 0 || own.PrivateKey == nil {
		return nil, fmt.Errorf("%w: a certificate with its private key is needed", secure.ErrConfig)
	}
	c := &tls.Config{
		MinVersion: tls.VersionTLS12,
		CipherSuites: []uint16{ // of TLS 1.2: forward secrecy and AEAD
			tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384, tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256, tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256, tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
		},
		SessionTicketsDisabled: true,
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) == 0 {
				return untrusted("there is none")
			}
			return verify(s.PeerCertificates)
		},
	}
	if only13 {
		c.MinVersion = tls.VersionTLS13
	}
	return c, nil
}
