// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"fmt"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/handshake"
	"github.com/otfabric/go-ads/secure"
)

// RegisterSecure adds the first route for this client to a device with Secure ADS: it
// connects once with TLS, sends the user and the password of the device, reads the
// answer, and closes. After that, [Dial] with the same options connects without a
// password, which it never sends itself.
//
// opts needs [WithTLS] with a fingerprint of the router: the password is not sent before
// its certificate matched, and a CA does not do. Nothing else is tried after an error.
// The device keeps the certificate and the NetID of this client, and takes the address
// that it sees. The other options are those of Dial, but WithRegistration.
//
// target is the NetID of the device that is meant. The router says its own only in its
// answer, after the login: when it is another one, the error matches [ErrOtherDevice],
// and the route exists there.
//
// An error matches [ErrNotSent] when the login was not sent, and [ErrOutcomeUnknown] when
// no valid answer came: the device may have the route then, and nothing is repeated. One
// that matches [secure.ErrRefused] and neither of them is a refusal, with
// [secure.RefusedLogin] for a wrong user or password.
//
// It is experimental: it was tested with software of Beckhoff, and not with a TwinCAT
// router.
func RegisterSecure(ctx context.Context, address string, target ams.NetID, login secure.Login, opts ...Option) (secure.Connection, error) {
	fail := func(format string, args ...any) (secure.Connection, error) {
		return secure.Connection{}, fmt.Errorf("ads: register at %s: %w", address, fmt.Errorf(format, args...))
	}
	cfg, err := configure(opts)
	switch {
	case err != nil:
		return fail("%w: %w", ErrNotSent, err)
	case cfg.tls == nil || cfg.register != nil:
		return fail("%w: %w: it needs WithTLS", ErrNotSent, secure.ErrConfig)
	case target == ams.NetID{}:
		return fail("%w: %w: the NetID of the device is needed", ErrNotSent, secure.ErrConfig)
	}
	full, host := withPort(address, DefaultSecurePort)
	hello, err := handshake.NewClient(*cfg.tls, host)
	if err != nil {
		return fail("%w: %w", ErrNotSent, err)
	}
	conn, err := cfg.dial(ctx, "tcp", full)
	if err != nil {
		return fail("%w: %w", ErrNotSent, err)
	}
	local, err := cfg.from(conn)
	if err != nil {
		return fail("%w: %w", ErrNotSent, err)
	}
	about, outcome, err := hello.Login(ctx, conn, cfg.ioTimeout, local.NetID, login)
	switch {
	case err != nil && outcome == handshake.NotSent:
		return fail("%w: %w", ErrNotSent, err)
	case err != nil && outcome == handshake.Unknown:
		return fail("%w: %w", ErrOutcomeUnknown, err)
	case err != nil:
		return fail("%w", err)
	case about.Router != target:
		return fail("%w: the route was added at %s, not at %s", ErrOtherDevice, about.Router, target)
	}
	return about, nil
}
