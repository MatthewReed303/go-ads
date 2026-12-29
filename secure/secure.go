// SPDX-License-Identifier: MIT

// Package secure says who is trusted with Secure ADS, which is ADS in TLS on TCP
// port 8016. Give a [Client] to client.WithTLS, and a [Server] to server.WithTLS.
//
// It is experimental: it was tested with software of Beckhoff, and not with a
// TwinCAT router. The API can change in any version. See docs/adr/0010.
//
// # TwinCAT
//
// A TwinCAT router with its default settings cannot be reached: it has TLS 1.2 with
// two cipher suites that Go does not have. Set it to TLS 1.3, in StaticRoutes.xml:
//
//	<RemoteConnections><Server><Tls><Version>tlsv1.3</Version></Tls></Server></RemoteConnections>
//
// # Trust
//
// Both sides present a certificate, and each verifies the other's, in one of two
// ways: by its fingerprint, or by the certificate authority (CA) that signed it.
// Nothing turns that off, a new certificate is never trusted by itself, and nothing
// falls back to ADS without TLS.
package secure

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"time"

	"github.com/otfabric/go-ads/ams"
)

// Errors of a connection with TLS; test for them with errors.Is.
var (
	// ErrConfig reports settings that are incomplete or contradict each other.
	// Nothing was sent.
	ErrConfig = errors.New("ads: secure: configuration")
	// ErrUntrusted reports a certificate of the other side that is not trusted.
	ErrUntrusted = errors.New("ads: secure: the certificate is not trusted")
	// ErrNoCommonTLS reports that the other side refused every version or cipher
	// suite of TLS that Go has. TwinCAT with its default settings does.
	ErrNoCommonTLS = errors.New("ads: secure: no version or cipher suite in common: TwinCAT needs TLS 1.3 in its settings")
	// ErrMalformed reports an identification that is not as it has to be.
	ErrMalformed = errors.New("ads: secure: malformed identification")
	// ErrRefused reports that the other side does not let us in, after the TLS
	// handshake. A [Refusal] can say why.
	ErrRefused = errors.New("ads: secure: refused")
)

// Refusal is the reason that a router gives when it refuses a connection. It is an
// error, for errors.Is and errors.As.
type Refusal uint8

// Reasons, as in AdsLib of Beckhoff.
const (
	RefusedVersion     Refusal = 1 // of the identification
	RefusedName        Refusal = 2 // the certificate does not have the host name
	RefusedCertificate Refusal = 3 // not known
	RefusedLogin       Refusal = 4 // unknown user, or wrong password
)

// Error implements error.
func (r Refusal) Error() string {
	names := [...]string{"", "version of the identification not supported", "the certificate does not match the host name", "unknown certificate", "unknown user or wrong password"}
	if r < 1 || int(r) >= len(names) {
		return fmt.Sprintf("reason %d", uint8(r))
	}
	return names[r]
}

// Fingerprint is the SHA-256 of a certificate in DER, as TwinCAT shows it.
type Fingerprint [sha256.Size]byte

// FingerprintOf returns the fingerprint of a certificate.
func FingerprintOf(c *x509.Certificate) Fingerprint { return sha256.Sum256(c.Raw) }

// ParseFingerprint reads 64 hex digits. Colons, dashes and spaces between bytes are
// ignored.
func ParseFingerprint(s string) (Fingerprint, error) {
	var f Fingerprint
	b, err := hex.DecodeString(strings.NewReplacer(":", "", "-", "", " ", "").Replace(s))
	if err != nil || len(b) != len(f) {
		return f, fmt.Errorf("%w: a fingerprint has 64 hex digits", ErrConfig)
	}
	copy(f[:], b)
	return f, nil
}

// String returns the fingerprint as 64 hex digits.
func (f Fingerprint) String() string { return hex.EncodeToString(f[:]) }

// Client is how a client proves who it is, and which router it trusts. Set either
// Fingerprints or Roots.
type Client struct {
	// Certificate is that of the client, with its key. The router has to trust it.
	Certificate tls.Certificate

	// Fingerprints of the router. One of them has to be that of its certificate,
	// which also has to be valid now. Several are for the time in which a
	// certificate is replaced. Get them over a channel that you trust, such as the
	// screen of the device: the answer to a broadcast search is no proof.
	Fingerprints []Fingerprint

	// Roots are the CAs that may have signed the certificate of the router. Those of
	// the operating system are never used. The certificate has to be valid now, be
	// made for a server if it says what it is for, and have Name.
	Roots *x509.CertPool
	// Name that the certificate has to have, with Roots: a host name or an IP
	// address. The default is the host that the client connects to.
	Name string
	// AllowLegacyCommonName takes the common name of a certificate that has no
	// subject alternative names, as those in the examples of Beckhoff. When it has
	// some, they decide. It does not count either when the CA, or one between, is
	// limited to some names (name constraints): those are not checked for it.
	AllowLegacyCommonName bool

	// TLS13Only refuses TLS 1.2.
	TLS13Only bool

	// Hostname is what the client calls itself; the default is that of the
	// operating system. A router with a CA can compare it with the certificate.
	Hostname string
}

// Server is how a server proves who it is, and which routers may connect.
type Server struct {
	// Certificate is that of the server, with its key.
	Certificate tls.Certificate
	// NetID is that of the server as a router. It has to be set. The devices behind
	// it can have others.
	NetID ams.NetID
	// Hostname is what the server calls itself; the default is that of the operating
	// system.
	Hostname string

	// Peers are who may connect: all with Fingerprints, or all with a Name, which
	// needs Roots.
	Peers []Peer
	// Roots are the CAs that may have signed the certificates of the peers.
	Roots *x509.CertPool
	// AllowLegacyCommonName is that of [Client].
	AllowLegacyCommonName bool

	// Login decides about a peer that is not known yet and presents a user and a
	// password, as client.RegisterSecure does. Without it, everybody who does is
	// refused. With it, every address can reach the TLS handshake and Login, and it goes
	// with Fingerprints only, not with Roots.
	//
	// When it returns true, the peer gets a route from the address that it has, and is
	// trusted until the server is closed. Nothing is written to a disk: to trust it
	// after that, keep the NetID and the fingerprint, and put them into Peers, and
	// the address into server.WithRoute.
	//
	// A server keeps 1024 such routes, one for each pair of a NetID and an address, and
	// 8 certificates for a NetID. When it has that many routes, a new login takes the
	// place of the one that was used longest ago and whose peer is not connected: a
	// route stays while its peer is connected, and a peer that was replaced logs in
	// again. Only when every one of them is in use, a login is refused after Login
	// returned true. The routes of server.WithRoute and Peers are not counted.
	//
	// The peer chooses its NetID. Decide whether this user may have it, also when
	// another peer has it already: both can then use it.
	//
	// It is called on a goroutine of its own, for at most 8 logins at the same time,
	// and has 5 seconds, or half of what is left of the handshake when that is less:
	// ctx ends then. A call that panics, ends its goroutine or returns later than that
	// refuses the login, and keeps its place until it returns; while all 8 are taken,
	// further logins are refused without a call. After 5 failures within a minute, an
	// IPv4 address or an IPv6 network of 64 bits is refused without asking; the server
	// remembers 1024 of them.
	Login func(ctx context.Context, r LoginRequest) bool

	// TLS13Only refuses TLS 1.2.
	TLS13Only bool
}

// Peer is a router or a client that may connect to a [Server]. The server takes only
// requests that come from its NetID. It needs a route as well: this says who it is,
// and the route from where it may come.
type Peer struct {
	NetID        ams.NetID
	Fingerprints []Fingerprint // of its certificate; several while one is replaced
	Name         string        // that its certificate has to have, with Roots
}

// Login is a user of a device, and the password. All of package fmt, log/slog and
// encoding/json print it as "redacted", or as a number inside a field that is not exported.
//
// It is not a struct with two texts, because fmt cannot call the methods of a field that
// is not exported, and would print the texts of a Login there.
type Login struct {
	get func() (user, password string)
}

// NewLogin returns the login of a user.
func NewLogin(user, password string) Login {
	return Login{func() (string, string) { return user, password }}
}

// User returns the user name. The zero Login has none.
func (l Login) User() string { user, _ := l.texts(); return user }

// Password returns the password.
func (l Login) Password() string { _, password := l.texts(); return password }

// Is reports whether l has this user and password. The time it takes tells neither how
// much of them is right nor how long the right ones are: it compares their SHA-256.
func (l Login) Is(user, password string) bool {
	u, p := l.texts()
	same := func(a, b string) int {
		x, y := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
		return subtle.ConstantTimeCompare(x[:], y[:])
	}
	return same(u, user)&same(p, password) == 1
}

func (l Login) texts() (user, password string) {
	if l.get == nil {
		return "", ""
	}
	return l.get()
}

const redacted = "redacted"

// Format implements [fmt.Formatter], for every verb.
func (Login) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte(redacted)) }

// LogValue implements [slog.LogValuer].
func (Login) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalText implements [encoding.TextMarshaler], which encoding/json uses.
func (Login) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// LoginRequest is what a [Server] knows about a peer that presents a login.
type LoginRequest struct {
	NetID       ams.NetID   // that it wants to have
	Fingerprint Fingerprint // of its certificate, whose key it has
	Remote      netip.Addr  // where it connects from
	Hostname    string      // that it gave itself; nothing verifies it
	Login       Login
}

// Connection says what is known about the other side of a connection.
type Connection struct {
	// Router is the Net ID that the router gave itself. The device that a request is
	// for can be another one, behind it.
	Router ams.NetID
	// Hostname is the name that it gave itself. Nothing verifies it, and it can have
	// any character.
	Hostname string
	// Fingerprint of its certificate, which was verified.
	Fingerprint Fingerprint
	// Name is the name that the certificate was verified to have, with roots. It is
	// empty with fingerprints: then the fingerprint is the whole proof.
	Name string
	// CommonName, SerialNumber and NotAfter are from that certificate, to tell it from
	// others: the common name of its subject, its serial number in hexadecimal digits,
	// and the end of its validity. Whoever made the certificate chose them, and with
	// fingerprints nobody else signed them. The certificate itself is not kept.
	CommonName   string
	SerialNumber string
	NotAfter     time.Time
	// Version and CipherSuite are the numbers of [crypto/tls].
	Version, CipherSuite uint16
}
