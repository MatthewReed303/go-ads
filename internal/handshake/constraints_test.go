// SPDX-License-Identifier: MIT

package handshake

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"testing"

	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
)

// A CA may be limited to some names. A common name is no way around that, on either
// side: crypto/x509 does not hold it against the constraints, so it does not count.
func TestNameConstraints(t *testing.T) {
	block := func(s string) []*net.IPNet {
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatal(err)
		}
		return []*net.IPNet{n}
	}
	permitDNS := func(c *x509.Certificate) { c.PermittedDNSDomains = []string{"allowed.example"} }
	excludeDNS := func(c *x509.Certificate) { c.ExcludedDNSDomains = []string{"plc.example"} }
	permitIP := func(c *x509.Certificate) { c.PermittedIPRanges = block("198.51.100.0/24") }
	excludeIP := func(c *x509.Certificate) { c.ExcludedIPRanges = block("192.0.2.0/24") }
	const host, address = "plc.example", "192.0.2.10"
	for name, c := range map[string]struct {
		limit  testcert.Option
		middle bool // the CA between has the constraints, and not the root
		name   string
		legacy bool
		ok     bool
	}{
		"DNS name outside":                {permitDNS, false, host, false, false},
		"DNS name excluded":               {excludeDNS, false, host, false, false},
		"DNS name inside":                 {permitDNS, false, "plc.allowed.example", false, true},
		"address outside":                 {permitIP, false, address, false, false},
		"address excluded":                {excludeIP, false, address, false, false},
		"address inside":                  {permitIP, false, "198.51.100.7", false, true},
		"common name outside":             {permitDNS, false, host, true, false},
		"common name excluded":            {excludeDNS, false, host, true, false},
		"common name inside":              {permitDNS, false, "plc.allowed.example", true, false}, // nobody checked it
		"common address outside":          {permitIP, false, address, true, false},
		"common address excluded":         {excludeIP, false, address, true, false},
		"common name, a CA between":       {permitDNS, true, host, true, false},
		"common address, a CA between":    {permitIP, true, address, true, false},
		"common name without constraints": {func(*x509.Certificate) {}, true, host, true, true},
	} {
		root := []testcert.Option{testcert.Authority()}
		if !c.middle {
			root = append(root, c.limit)
		}
		ca := testcert.New(t, nil, root...)
		signer := ca
		if c.middle {
			signer = testcert.New(t, ca, testcert.Authority(), c.limit)
		}
		naming := testcert.DNS(c.name)
		switch {
		case c.legacy:
			naming = testcert.CommonName(c.name)
		case net.ParseIP(c.name) != nil:
			naming = testcert.IP(c.name)
		}
		limited := testcert.New(t, signer, naming)
		// The other side of each case has a certificate without fault.
		free := testcert.New(t, nil, testcert.Authority())
		for _, version := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
			t.Run(name+", server, "+tls.VersionName(version), func(t *testing.T) {
				w := shared(ca, testcert.New(t, free, testcert.DNS("client")), limited)
				w.s.Roots, w.c.Name, w.c.AllowLegacyCommonName = free.Pool(), c.name, c.legacy
				client, _ := meet(t, w, version)
				if errors.Is(client.err, secure.ErrUntrusted) == c.ok || (client.err == nil) != c.ok {
					t.Error(client.err)
				}
			})
			t.Run(name+", client, "+tls.VersionName(version), func(t *testing.T) {
				w := shared(ca, limited, testcert.New(t, free, testcert.DNS("plc.example")))
				w.c.Roots, w.s.Peers[0].Name, w.s.AllowLegacyCommonName = free.Pool(), c.name, c.legacy
				_, server := meet(t, w, version)
				if errors.Is(server.err, secure.ErrUntrusted) == c.ok || (server.err == nil) != c.ok {
					t.Error(server.err)
				}
			})
		}
	}
}

// One chain without constraints is enough for a common name.
func TestNameConstraintsOfOneChain(t *testing.T) {
	ca := testcert.New(t, nil, testcert.Authority())
	bound := testcert.New(t, ca, testcert.Authority(), func(c *x509.Certificate) { c.PermittedDNSDomains = []string{"allowed.example"} })
	free := testcert.Again(t, ca, bound, testcert.Authority())
	server := testcert.New(t, bound, testcert.CommonName("plc.example"))
	w := shared(ca, testcert.New(t, ca, testcert.DNS("client")), server)
	w.c.AllowLegacyCommonName = true
	if c, _ := meet(t, w, tls.VersionTLS13); !errors.Is(c.err, secure.ErrUntrusted) {
		t.Errorf("the chain with constraints only: %v", c.err)
	}
	w.s.Certificate.Certificate = append(w.s.Certificate.Certificate, free.Certificate.Certificate[0])
	if c, s := meet(t, w, tls.VersionTLS13); c.err != nil || s.err != nil {
		t.Errorf("both chains: %v, %v", c.err, s.err)
	}
}
