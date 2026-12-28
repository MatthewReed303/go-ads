// SPDX-License-Identifier: MIT

// Command secure connects to a device with Secure ADS, which is ADS in TLS: both sides
// show a certificate, and each checks the fingerprint of the other. With -user it
// first adds the route for this client, with the password of a user of the device
// from the environment variable ADS_PASSWORD.
//
//	go run ./examples/pki -name client
//	secure -address 192.0.2.10 -cert pki/client.crt -key pki/client.key -fingerprint <of the device>
//
// What TLS adds: nobody on the network reads or changes the traffic, the device is the
// one with that certificate, and the client is one that the device knows, with the
// NetID that the device has for it. What it does not add: users and rights. A client
// that is let in can do everything that plain ADS allows, and the password is used
// once, to add a route, not to log in. Secure ADS is experimental here and was not
// tested with a TwinCAT router.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/examples/internal/cli"
	"github.com/otfabric/go-ads/examples/internal/pki"
	"github.com/otfabric/go-ads/internal/simplc"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

// config is who this client is, and whom it trusts.
type config struct {
	Certificate tls.Certificate
	// Device is the fingerprint of the certificate of the device. Get it over a
	// channel that you trust, such as the screen of the device.
	Device secure.Fingerprint
	// Login adds the route first, when it has a user.
	Login secure.Login
}

func main() {
	cert := flag.String("cert", "pki/client.crt", "certificate of this client, PEM")
	key := flag.String("key", "pki/client.key", "its key, PEM")
	fingerprint := flag.String("fingerprint", "", "SHA-256 of the certificate of the device, 64 hex digits")
	user := flag.String("user", "", "user of the device, to add the route first; the password is in ADS_PASSWORD")

	// Without -address: a simulated device and two certificates that live as long
	// as this process, to see what a connection looks like.
	var simulated config
	start := func() (*simplc.PLC, error) {
		plc, cfg, err := simulate()
		simulated = cfg
		return plc, err
	}
	cli.MainWith(start, simplc.Device, func(ctx context.Context, w io.Writer, t simplc.Target) error {
		if *fingerprint == "" {
			return run(ctx, w, t, simulated)
		}
		var cfg config
		var err error
		if cfg.Device, err = secure.ParseFingerprint(*fingerprint); err != nil {
			return fmt.Errorf("-fingerprint: %w", err)
		}
		if cfg.Certificate, err = tls.LoadX509KeyPair(*cert, *key); err != nil {
			return err
		}
		if *user != "" {
			// Not a flag: the arguments of a process are visible to others.
			cfg.Login = secure.NewLogin(*user, os.Getenv("ADS_PASSWORD"))
		}
		return run(ctx, w, t, cfg)
	})
}

func run(ctx context.Context, w io.Writer, t simplc.Target, cfg config) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out := cli.NewPrinter(w)

	// Nothing turns the check off, and nothing falls back to ADS without TLS.
	trust := client.WithTLS(secure.Client{
		Certificate:  cfg.Certificate,
		Fingerprints: []secure.Fingerprint{cfg.Device},
		TLS13Only:    true,
	})

	if cfg.Login.User() != "" {
		// Once: the device keeps the certificate and the NetID of this client, and
		// takes the address that it sees. The password is sent only after the
		// certificate of the device matched, and never again.
		about, err := client.RegisterSecure(ctx, t.Address, t.Device.NetID, cfg.Login, t.Options(trust)...)
		switch {
		case err == nil:
			out.Printf("route added at %v\n", about.Router)
		case errors.Is(err, secure.RefusedLogin):
			return fmt.Errorf("the device refused the user or the password: %w", err)
		case errors.Is(err, client.ErrOutcomeUnknown):
			// The login was sent. The device may have the route: connect, and
			// look. Sending the password again counts as a failure there when
			// it was wrong, and 5 failures lock the address out for a minute.
			return fmt.Errorf("no answer to the login, the route may exist: %w", err)
		default:
			return fmt.Errorf("add the route: %w", err)
		}
	}

	c, err := t.Dial(ctx, trust)
	switch {
	case errors.Is(err, secure.ErrUntrusted):
		// The certificate at that address is not the one of -fingerprint. Do not
		// go on without TLS, and do not take the new fingerprint from the error.
		return fmt.Errorf("this is not the device, or its certificate was replaced: %w", err)
	case errors.Is(err, secure.ErrRefused):
		return fmt.Errorf("the device does not know this certificate: add the route with -user: %w", err)
	case err != nil:
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = c.Close() }()

	about, ok := c.Secure()
	if !ok {
		return errors.New("the connection has no TLS")
	}
	// The router is the end of the TLS connection. A device behind it is reached
	// through it, and trusted because the router is.
	out.Printf("router %v, certificate as expected: %v, %s\n", about.Router, about.Fingerprint == cfg.Device, tls.VersionName(about.Version))

	level, err := client.Read[int16](ctx, c.Device(t.Device), "Main.level")
	if err != nil {
		return fmt.Errorf("read Main.level: %w", err)
	}
	out.Printf("Main.level: %d\n", level)
	return out.Err()
}

// simulate starts a device with Secure ADS that knows one client, and returns what
// that client needs.
func simulate() (*simplc.PLC, config, error) {
	device, deviceFP, err := certificate("device")
	if err != nil {
		return nil, config{}, err
	}
	me, myFP, err := certificate("client")
	if err != nil {
		return nil, config{}, err
	}
	plc, err := simplc.Start(server.WithTLS(secure.Server{
		Certificate: device,
		NetID:       simplc.Device.NetID,
		// A peer says who the client is: its NetID and its certificate. The route
		// of the device says from where it may come. It needs both.
		Peers: []secure.Peer{{NetID: simplc.Local.NetID, Fingerprints: []secure.Fingerprint{myFP}}},
	}))
	if err != nil {
		return nil, config{}, err
	}
	return plc, config{Certificate: me, Device: deviceFP}, nil
}

func certificate(name string) (tls.Certificate, secure.Fingerprint, error) {
	cert, key, err := pki.New(name, time.Hour)
	if err != nil {
		return tls.Certificate{}, secure.Fingerprint{}, err
	}
	pair, err := pki.Load(cert, key)
	if err != nil {
		return tls.Certificate{}, secure.Fingerprint{}, err
	}
	return pair, secure.FingerprintOf(pair.Leaf), nil
}
