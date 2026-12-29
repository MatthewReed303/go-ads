// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/capture"
	"github.com/otfabric/go-ads/secure"
)

// Limits bounds what a client accepts and keeps. A zero field means the
// default.
type Limits struct {
	FrameData     int // bytes of data in a frame, sent or received; 16 MiB, and 40 at least
	Requests      int // requests waiting for an answer; 256
	Subscriptions int // subscriptions of the client; 1024
	Handles       int // open symbol handles; 4096
	Symbols       int // entries of a symbol table; 1,000,000
	Types         int // entries of a type table; 1,000,000
	TypeDepth     int // of types in types; 64, see [adscodec.TypeLimits]
	TypeValues    int // parts of one structured value; 1,000,000
	TypeMemory    int // estimated bytes of a type table when it is prepared, and of the types of one symbol that are read one by one (4 MiB); see [adscodec.TypeLimits].Memory
	SumItems      int // items of a sum command; 500, the most Beckhoff specifies
	FileBlock     int // bytes of a file in one request; 64 KiB
	FileBytes     int // bytes of a file that is read, written or added to another one; 1 GiB
	FileEntries   int // entries of a listing of files; 100,000
	Memory        int // bytes in requests, their answers, notification frames and queues together; 64 MiB
}

func (l Limits) withDefaults() (Limits, error) {
	for _, f := range []struct {
		name string
		v    *int
		def  int
	}{
		{"FrameData", &l.FrameData, 16 << 20}, {"Requests", &l.Requests, 256}, {"Subscriptions", &l.Subscriptions, 1024},
		{"Handles", &l.Handles, 4096}, {"Symbols", &l.Symbols, 1_000_000}, {"Types", &l.Types, 1_000_000}, {"TypeDepth", &l.TypeDepth, 64}, {"TypeValues", &l.TypeValues, 1_000_000},
		{"SumItems", &l.SumItems, 500}, {"FileBlock", &l.FileBlock, 64 << 10}, {"FileBytes", &l.FileBytes, 1 << 30}, {"FileEntries", &l.FileEntries, 100_000},
		{"Memory", &l.Memory, 64 << 20},
	} {
		if *f.v == 0 {
			*f.v = f.def
		}
		if *f.v < 0 || uint64(*f.v) > math.MaxUint32/2 {
			return l, fmt.Errorf("ads: limit %s is %d", f.name, *f.v)
		}
	}
	if l.FrameData < minFrameData {
		return l, fmt.Errorf("ads: limit FrameData is %d, and a frame needs %d", l.FrameData, minFrameData)
	}
	return l, nil
}

// frame returns FrameData as a transport takes it, in the range that withDefaults keeps
// it in.
func (l Limits) frame() uint32 {
	return uint32(min(max(l.FrameData, minFrameData), math.MaxUint32/2))
}

// minFrameData is the least that Limits.FrameData can be: the longest fixed part of a
// command, which is the request of a subscription. What is computed from the limit
// takes the 8 to 32 bytes around a value from it, and has to have something left.
const minFrameData = adscodec.AddNotificationLen

// Compatibility names a known deviation from the published protocol that a
// client accepts. All are off by default.
type Compatibility int

const (
	// DotNetNotificationLength accepts notifications whose stream length is
	// exactly 4 too small. The ADS server of Beckhoff's .NET packages
	// (Beckhoff.TwinCAT.Ads.Server, seen with 8.0.123) sends them.
	DotNetNotificationLength Compatibility = 1 << iota
)

const defaultTimeout = 5 * time.Second

type config struct {
	total      *counters // of the session that the client is of, or nil
	local      *ams.Addr
	register   *uint16
	timeout    time.Duration
	ioTimeout  time.Duration
	limits     Limits
	compatible Compatibility
	utf8       bool // every STRING is
	pruning    bool
	single     bool // no sum commands
	logger     *slog.Logger
	recorder   *capture.Recorder
	transport  string // for the recorder
	tls        *secure.Client
	dial       func(ctx context.Context, network, address string) (net.Conn, error)
}

// Option configures [Dial].
type Option func(*config)

// WithLocalAddr sets the AMS address of the client, which the device needs a
// route to. The default is the local IPv4 address with ".1.1" and port 33000.
func WithLocalAddr(a ams.Addr) Option { return func(c *config) { c.local = &a } }

// WithRegistration is for a program on the machine of an AMS router, such as a TwinCAT
// system: [Dial] asks the router for an AMS port, 0 for any that is free. The address of
// the client is then the NetID of the router with that port, see [Client.LocalAddr], and
// it needs no route. A port that the router does not give is [ErrPortRefused].
//
// The address to dial is [LocalRouterAddress], unless the router was set up otherwise. It
// goes with neither [WithLocalAddr] nor [WithTLS]. [Client.Close] gives the port back. A
// program that ends without it can leave the port taken for a while, so prefer 0 to a
// fixed port. A [Session] gets another port with each connection when it is 0.
//
// It is experimental. Beckhoff names these frames and does not describe them; what is in
// them was measured at the router of its .NET packages, and at no TwinCAT router.
func WithRegistration(port uint16) Option { return func(c *config) { c.register = &port } }

// WithRequestTimeout sets the limit of a request whose context has no earlier
// deadline; 5 s by default.
func WithRequestTimeout(d time.Duration) Option { return func(c *config) { c.timeout = d } }

// WithFrameTimeout sets how long one frame may take to arrive once it began,
// and to leave; 10 s by default. The connection is closed after that.
func WithFrameTimeout(d time.Duration) Option { return func(c *config) { c.ioTimeout = d } }

// WithLimits changes the limits of the client.
func WithLimits(l Limits) Option { return func(c *config) { c.limits = l } }

// WithCompatibility accepts known deviations; see [Compatibility].
func WithCompatibility(m Compatibility) Option { return func(c *config) { c.compatible |= m } }

// WithPruning deletes a notification at the device when a sample comes for one that this
// client does not have, as from an earlier connection with the same address.
//
// Use it only when this client is the ONLY user of its AMS address, NetID and port. A
// device knows a client by nothing else, so another program with the same address would
// lose its notifications.
//
// Nothing is deleted at a device while a subscription is being made there, nor after one
// that ended with [ErrOutcomeUnknown], until the connection ends or the device restarts:
// the sample can be of that one. One request is on its way at a time, each number is tried
// once in a connection, and at most 1024 are remembered; samples of others are dropped as
// without the option. [Stats] counts what was deleted.
func WithPruning() Option { return func(c *config) { c.pruning = true } }

// WithLogger sets a logger. It is called on a goroutine of its own, through a
// queue that drops records when the logger is slow, and gets one record of a
// kind each second at most. It never gets values of symbols. The default logs
// nothing.
func WithLogger(l *slog.Logger) Option { return func(c *config) { c.logger = l } }

// WithRecorder keeps the frames of each connection in r, which can be that of more than one
// client. A request is recorded when it is given to the connection, and an answer or a
// notification when all of it is there. It is experimental; see docs/adr/0020-live-tracing.md.
//
// The connection waits for r only while a frame is copied, never for a report or a file. r has
// the values that are read and written, also with TLS. With it, a frame that comes is in memory
// before Limits.Memory is looked at: one at a time, and at most Limits.FrameData.
func WithRecorder(r *capture.Recorder) Option { return func(c *config) { c.recorder = r } }

// WithTLS connects with Secure ADS, to port [DefaultSecurePort] when the address has
// no other. It is experimental, and does not reach a TwinCAT router with its default
// settings: see package secure. When it fails, [Dial] fails: nothing is sent without
// TLS. The time of [WithFrameTimeout] limits the TLS handshake, and what follows it
// before the first request.
func WithTLS(s secure.Client) Option { return func(c *config) { c.tls = &s } }

// WithUTF8Strings takes every STRING for UTF-8, whatever the device says: for PLC
// programs with the project setting "UTF8 Encoding for STRING" on a device that does not
// report it. TwinCAT does from 3.1.4026 on, and then this option is not needed. It is
// for all devices of the client.
func WithUTF8Strings() Option { return func(c *config) { c.utf8 = true } }

// WithDialer sets the function that opens the TCP connection. [Dial] calls it
// once, with its own context.
func WithDialer(dial func(ctx context.Context, network, address string) (net.Conn, error)) Option {
	return func(c *config) { c.dial = dial }
}
