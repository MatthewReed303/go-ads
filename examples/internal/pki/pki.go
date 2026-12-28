// SPDX-License-Identifier: MIT

// Package pki makes the certificates of the examples for Secure ADS: one that signed
// itself, for a side that the other one knows by its fingerprint.
package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"time"

	"github.com/otfabric/go-ads/secure"
)

// New returns a certificate with a new key, in PEM. It is for both ends of a
// connection. The other side has to be given its fingerprint over a channel that is
// trusted: nothing else says whose certificate it is.
func New(name string, valid time.Duration) (cert, key []byte, err error) {
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: name},
		// An hour back, for a peer whose clock is behind.
		NotBefore:   now.Add(-time.Hour),
		NotAfter:    now.Add(valid),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &private.PublicKey, private)
	if err != nil {
		return nil, nil, err
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		return nil, nil, err
	}
	cert = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	key = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	return cert, key, nil
}

// Create writes a new certificate to dir/name.crt and its key to dir/name.key, which
// only the owner can read. It replaces no file: a key that is overwritten is gone,
// and with it every route that names its fingerprint.
func Create(dir, name string, valid time.Duration) (secure.Fingerprint, error) {
	cert, key, err := New(name, valid)
	if err != nil {
		return secure.Fingerprint{}, err
	}
	pair, err := Load(cert, key)
	if err != nil {
		return secure.Fingerprint{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return secure.Fingerprint{}, err
	}
	if err := write(filepath.Join(dir, name+".key"), key, 0o600); err != nil {
		return secure.Fingerprint{}, err
	}
	if err := write(filepath.Join(dir, name+".crt"), cert, 0o644); err != nil {
		return secure.Fingerprint{}, err
	}
	return secure.FingerprintOf(pair.Leaf), nil
}

// Load is tls.X509KeyPair, which also checks that the key is that of the certificate.
func Load(cert, key []byte) (tls.Certificate, error) {
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("certificate and key: %w", err)
	}
	return pair, nil
}

func write(name string, b []byte, mode os.FileMode) (err error) {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	_, err = f.Write(b)
	return err
}
