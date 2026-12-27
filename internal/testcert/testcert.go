// SPDX-License-Identifier: MIT

// Package testcert makes certificates for tests. Nothing else may import it.
package testcert

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/otfabric/go-ads/secure"
)

// Cert is a certificate with its key.
type Cert struct {
	tls.Certificate
	key crypto.Signer
}

// Option changes a certificate before it is signed.
type Option func(*x509.Certificate)

// CommonName sets the common name.
func CommonName(s string) Option { return func(c *x509.Certificate) { c.Subject.CommonName = s } }

// DNS adds an alternative name.
func DNS(s string) Option { return func(c *x509.Certificate) { c.DNSNames = append(c.DNSNames, s) } }

// IP adds an address.
func IP(s string) Option {
	return func(c *x509.Certificate) { c.IPAddresses = append(c.IPAddresses, net.ParseIP(s)) }
}

// Usage says what the certificate is for.
func Usage(u x509.ExtKeyUsage) Option {
	return func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{u} }
}

// Authority makes it a CA.
func Authority() Option {
	return func(c *x509.Certificate) {
		c.IsCA, c.BasicConstraintsValid, c.KeyUsage = true, true, x509.KeyUsageCertSign
	}
}

// Valid sets the dates, relative to now.
func Valid(from, to time.Duration) Option {
	return func(c *x509.Certificate) { c.NotBefore, c.NotAfter = time.Now().Add(from), time.Now().Add(to) }
}

// New makes a certificate that signer signed, or itself when that is nil.
func New(t testing.TB, signer *Cert, opts ...Option) *Cert {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return sign(t, signer, key, opts)
}

// NewRSA is New with an RSA key, as TwinCAT has.
func NewRSA(t testing.TB, signer *Cert, opts ...Option) *Cert {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return sign(t, signer, key, opts)
}

// Again makes another certificate for the key of c.
func Again(t testing.TB, signer, c *Cert, opts ...Option) *Cert {
	t.Helper()
	return sign(t, signer, c.key, opts)
}

func sign(t testing.TB, signer *Cert, key crypto.Signer, opts []Option) *Cert {
	t.Helper()
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "test"}, KeyUsage: x509.KeyUsageDigitalSignature}
	Valid(-time.Hour, time.Hour)(c)
	for _, o := range opts {
		o(c)
	}
	parent, by, chain := c, key, [][]byte(nil)
	if signer != nil {
		parent, by, chain = signer.Leaf, signer.key, signer.Certificate.Certificate
	}
	der, err := x509.CreateCertificate(rand.Reader, c, parent, key.Public(), by)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &Cert{tls.Certificate{Certificate: append([][]byte{der}, chain...), PrivateKey: key, Leaf: leaf}, key}
}

// Fingerprint returns the fingerprint.
func (c *Cert) Fingerprint() secure.Fingerprint { return secure.FingerprintOf(c.Leaf) }

// Pool returns a pool with only this certificate.
func (c *Cert) Pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(c.Leaf)
	return p
}
