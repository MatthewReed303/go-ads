// SPDX-License-Identifier: MIT

package adsmqtt

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/secure"
)

// ErrConfig reports a [Config] that cannot be used.
var ErrConfig = errors.New("ads over mqtt: configuration")

// Config says which broker to use, and as whom.
type Config struct {
	// Address of the broker: a host, with a port if it is not 8883, or 1883 without TLS.
	Address string
	// Network is the name of the network, with which all topics begin.
	Network string
	// NetID is the own one. No one else on the network may have it, not even another program
	// on this computer: both would get the messages of each other, and when one goes, it goes
	// for both.
	NetID ams.NetID

	// TLS for the connection to the broker. Without it, InsecurePlain has to be set: the
	// login and every value are readable on the way then.
	TLS           *TLS
	InsecurePlain bool
	// Login at the broker, if it wants one.
	Login secure.Login
	// ClientID for the broker; a random one by default, which a [client.Session] and [Serve]
	// keep. A broker ends the connection of whoever had the same one before.
	ClientID string

	// Name of this computer or program in the document for the search.
	Name string
	// NoRetain does not leave the document of this station at the broker. A device publishes it
	// again when it sees that of a new station; a client does not. [Discover] publishes nothing,
	// so it finds a station with NoRetain only by chance.
	NoRetain bool

	Limits Limits
	// KeepAlive is how often the broker is asked whether it is there; 10 s by default. It is
	// in whole seconds.
	KeepAlive time.Duration
	// Timeout for a message to leave, and for connecting when the context has no earlier
	// deadline; 5 s by default.
	Timeout time.Duration
	// Dial opens the connection to the broker, below TLS; that of [net.Dialer] by default.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// Events, when set, is told what happened. Each connection to the broker calls it on a
	// goroutine of its own, one event after the other, so it has to be safe for calls from
	// several goroutines only when the configuration is used for several connections. A
	// function that is slow delays the next event and nothing else: 64 events wait for it,
	// and those beyond are counted in [Stats].EventsDropped and not delivered. The end of a
	// connection always has room. A panic in it is counted and loses that event.
	//
	// Close of a connection or a listener returns after the function has returned for its
	// last event, which is [Lost], and neither the function nor the logger is called
	// after a Close has returned. A Close waits [EventsPatience] for them at most: for a
	// call that has not returned by then, it returns [ErrEventsRunning], and that one call
	// may still run. An end in order waits no longer than its context: the connection and
	// the listener have a method CloseContext(ctx) for it, with which Shutdown of a
	// client and of a server close. The time is that of each call: one whose context has
	// ended takes nothing from a Close elsewhere. [ErrEventsRunning] is what Close and CloseContext
	// of the listener of [Listen] return. Close and Shutdown of the client of [Dial]
	// do not return it, and neither do Shutdown of a server and [Serve]: with them, what
	// was not delivered is counted in [Stats].EventsDropped and nothing else tells it.
	// The function may close the connection or the listener itself: that Close does not
	// wait for it, and no further event is delivered. It may also close the connection
	// of one peer of a listener, which goes on with its events.
	Events func(Event)
	// Logger, when set, gets a record for what Events is told, with fixed messages that
	// OBSERVABILITY.md of the core module lists. None has a value, a login or a text that
	// a peer chose. It is called on the goroutine of Events.
	Logger *slog.Logger
	// Counters, when set, counts: see [Counters].
	Counters *Counters

	eventsPatience time.Duration    // of a test, in place of EventsPatience
	logClock       func() time.Time // of a test, for what is logged once a second
	beforeCall     func()           // of a test: called when a call of the logger or of Events is about to be made
}

func (c Config) patience() time.Duration { return cmp.Or(c.eventsPatience, EventsPatience) }

func (c Config) clock() time.Time {
	if c.logClock != nil {
		return c.logClock()
	}
	return time.Now()
}

// TLS says whom to trust as the broker. The name in its certificate is always checked.
type TLS struct {
	Roots       *x509.CertPool   // the authorities; required, those of the system are not used by themselves
	Certificate *tls.Certificate // of the client, if the broker wants one
	ServerName  string           // expected in the certificate; the host of the address by default
}

// Limits bound what strangers on the network can use up. Zero is the default.
type Limits struct {
	FrameData int // bytes behind the AMS header of a frame; 16 MiB
	Queue     int // bytes that wait to be read, for all peers; 32 MiB
	Peers     int // clients of a device at the same time; 64
}

// Event is something that an operator may want to know. It never has data or a password.
type Event struct {
	Kind   EventKind
	Source ams.Addr // who sent it, as the frame claims
	Reason string
}

// EventKind says what an [Event] is about.
type EventKind int

// The kinds of events.
//
// Connected means that this station has completed its setup: it is connected to the broker,
// which has acknowledged its subscriptions, and has sent its document if it publishes one. When
// the broker refuses the documents of others, [Limited] says so before. Connected promises
// nothing about a message: with QoS 0, one can still be lost. Nor does it say that a device at
// the other end is there or does what it is asked. Only its answer does.
const (
	Dropped   EventKind = iota + 1 // a message, for the Reason
	PeerGone                       // a station said that it is gone, or the broker lost it, or it seems to have started again
	Limited                        // the broker allows less than wanted, for the Reason
	Connected                      // this station is set up: see below
	Lost                           // the connection to the broker, for the Reason
)

const (
	defaultTLSPort   = "8883"
	defaultPlainPort = "1883"
	// A topic of a network with a name of the greatest length fits a message beside a frame.
	maxNetwork = 256
)

func (c Config) prepare() (Config, error) {
	bad := func(format string, args ...any) (Config, error) {
		return c, fmt.Errorf("%w: %s", ErrConfig, fmt.Sprintf(format, args...))
	}
	port := defaultTLSPort
	switch {
	case c.Address == "":
		return bad("no address of a broker")
	case c.Network == "" || len(c.Network) > maxNetwork || !utf8.ValidString(c.Network) || strings.ContainsAny(c.Network, "+#\x00"):
		return bad("a network name has 1 to %d bytes and none of + and #", maxNetwork)
	case strings.HasPrefix(c.Network, "$"):
		return bad("topics with $ belong to the broker")
	case c.NetID == ams.NetID{}:
		return bad("no AMS NetID")
	case (c.TLS == nil) != c.InsecurePlain:
		return bad("either TLS or InsecurePlain")
	case c.TLS != nil && c.TLS.Roots == nil:
		return bad("TLS without Roots")
	case c.Limits.FrameData < 0 || c.Limits.Queue < 0 || c.Limits.Peers < 0 || c.KeepAlive < 0 || c.Timeout < 0:
		return bad("a negative limit or time")
	case c.KeepAlive%time.Second != 0 || c.KeepAlive > 18*time.Hour:
		return bad("KeepAlive is in seconds, and at most 18 hours")
	}
	if c.TLS == nil {
		port = defaultPlainPort
	}
	host, _, err := net.SplitHostPort(c.Address)
	if err != nil {
		host = strings.Trim(c.Address, "[]")
		c.Address = net.JoinHostPort(host, port)
	}
	if c.TLS != nil && c.TLS.ServerName == "" {
		t := *c.TLS
		t.ServerName = host
		c.TLS = &t
	}
	for _, d := range []struct {
		v *int
		n int
	}{{&c.Limits.FrameData, 16 << 20}, {&c.Limits.Queue, 32 << 20}, {&c.Limits.Peers, 64}} {
		if *d.v == 0 {
			*d.v = d.n
		}
	}
	if c.Limits.FrameData > maxFrameData {
		return bad("a message of MQTT has room for %d bytes of a frame", maxFrameData)
	}
	if c.KeepAlive == 0 {
		c.KeepAlive = 10 * time.Second
	}
	if c.Timeout == 0 {
		c.Timeout = 5 * time.Second
	}
	if c.Dial == nil {
		c.Dial = new(net.Dialer).DialContext
	}
	if c.Events == nil {
		c.Events = func(Event) {}
	}
	if c.Counters == nil {
		c.Counters = new(Counters) // which nobody reads
	}
	return c.withClientID(), nil
}

// withClientID chooses the client ID once for all connections that follow each other. The
// broker then ends the one before, and says so to the others, before it takes the next: said
// later, it would look like the end of the new one.
func (c Config) withClientID() Config {
	if c.ClientID == "" {
		var b [8]byte
		_, _ = rand.Read(b[:]) // it does not fail
		c.ClientID = "go-ads-" + hex.EncodeToString(b[:])
	}
	return c
}
