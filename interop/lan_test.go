//go:build interop

// SPDX-License-Identifier: MIT

package interop

import (
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
)

// lan is the network of a test, and how its connections are made: in plain ADS, or
// with Secure ADS. The tests are the same for both.
type lan struct {
	name, subnet string
	tls          *identities // nil without TLS
}

// identities are the certificates of a test. Those of the reference clients and of
// package server have a fingerprint or a CA in common, those of the reference server
// and of package client always a CA: the .NET router takes incoming connections in
// no other way.
type identities struct {
	dir            string
	pins           bool
	ca             *testcert.Cert
	server, client *testcert.Cert
}

// The adapters that have Secure ADS. testWithout checks that the others say they have not.
var (
	secureClients = []string{"beckhoff-dotnet", "adslib"}
	secureServers = []string{"beckhoff-dotnet"}
)

func newIdentities(t *testing.T, subnet string, pins bool) *identities {
	t.Helper()
	ca := testcert.NewRSA(t, nil, testcert.Authority(), testcert.CommonName("test CA"))
	addresses := []testcert.Option{testcert.CommonName("server"), testcert.IP("127.0.0.1")}
	for n := 1; n < 255; n++ {
		addresses = append(addresses, testcert.IP(fmt.Sprint(subnet, n)))
	}
	i := &identities{dir: t.TempDir(), pins: pins, ca: ca, server: testcert.NewRSA(t, ca, addresses...), client: testcert.NewRSA(t, ca, testcert.CommonName("client"), testcert.DNS("client"))}
	for name, c := range map[string]*testcert.Cert{"server": i.server, "client": i.client, "ca": ca} {
		var b []byte
		for _, der := range c.Certificate.Certificate {
			b = append(b, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
		}
		if c != ca {
			key, err := x509.MarshalPKCS8PrivateKey(c.PrivateKey)
			if err != nil {
				t.Fatal(err)
			}
			b = append(b, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})...)
		}
		// The user of the images is another one, and these keys protect nothing.
		if err := os.WriteFile(filepath.Join(i.dir, name+".pem"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(i.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return i
}

// only returns those of the adapters that can take part.
func (n lan) only(adapters, able []string) []string {
	if n.tls == nil {
		return adapters
	}
	return slices.DeleteFunc(slices.Clone(adapters), func(a string) bool { return !slices.Contains(able, a) })
}

func (n lan) port() string {
	if n.tls != nil {
		return "8016"
	}
	return "48898"
}

// at are the arguments of docker run for a container with an address.
func (n lan) at(ip string) []string {
	args := []string{"--network", n.name, "--ip", ip}
	if n.tls != nil {
		args = append(args, "-v", n.tls.dir+":/tls:ro")
	}
	return args
}

// serve starts a reference server, and returns its container.
func (n lan) serve(t *testing.T, ip, adapter string, args ...string) string {
	t.Helper()
	if n.tls != nil {
		args = append(args, "--tls-cert", "/tls/server.pem", "--tls-ca", "/tls/ca.pem")
	}
	id := container(t, slices.Concat(n.at(ip), []string{"-p", "127.0.0.1::" + n.port(), image(adapter), "server"}, args)...)
	healthy(t, id)
	return id
}

// clientFlags are those of a reference client.
func (n lan) clientFlags() []string {
	switch {
	case n.tls == nil:
		return nil
	case n.tls.pins:
		return []string{"--tls-cert", "/tls/client.pem", "--tls-fingerprint", n.tls.server.Fingerprint().String()}
	}
	return []string{"--tls-cert", "/tls/client.pem", "--tls-ca", "/tls/ca.pem"}
}

// serverFlags are those of the test server.
func (n lan) serverFlags() []string {
	switch {
	case n.tls == nil:
		return nil
	case n.tls.pins:
		return []string{"-tls", "/tls/server.pem", "-tls-fingerprint", n.tls.client.Fingerprint().String()}
	}
	return []string{"-tls", "/tls/server.pem", "-tls-ca", "/tls/ca.pem"}
}

func (n lan) address(t *testing.T, id string) string {
	t.Helper()
	return docker(t, "port", id, n.port()+"/tcp")
}

// options are those of package client, before the ones of the test.
func (n lan) options(opts ...client.Option) []client.Option {
	if n.tls == nil {
		return opts
	}
	s := secure.Client{Certificate: n.tls.client.Certificate, Roots: n.tls.ca.Pool()}
	if n.tls.pins {
		s.Roots, s.Fingerprints = nil, []secure.Fingerprint{n.tls.server.Fingerprint()}
	}
	return append([]client.Option{client.WithTLS(s)}, opts...)
}
