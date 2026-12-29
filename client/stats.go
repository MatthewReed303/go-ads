// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/otfabric/go-ads/adscodec"
)

// Stats counts what a client did and dropped since [Dial].
type Stats struct {
	Requests      uint64 `json:"requests"`      // sent
	Answers       uint64 `json:"answers"`       // delivered to a request, errors included
	Notifications uint64 `json:"notifications"` // frames received
	SamplesLost   uint64 `json:"samplesLost"`   // by full notification queues or the memory limit
	Malformed     uint64 `json:"malformed"`     // frames that were dropped or ended the connection
	Unmatched     uint64 `json:"unmatched"`     // late answers, and samples and frames nobody waits for
	Compatibility uint64 `json:"compatibility"` // frames accepted because of [WithCompatibility]
	LogDropped    uint64 `json:"logDropped"`    // log records lost because the logger was slow
	Pruned        uint64 `json:"pruned"`        // notifications deleted because of [WithPruning]
	PruneFailed   uint64 `json:"pruneFailed"`   // the device or the connection did not do it
	// How the requests ended. Each request that was asked for counts in one of them, or in
	// none when it was answered without an error.
	DeviceErrors   uint64 `json:"deviceErrors"`   // answered with an ADS error code
	Timeouts       uint64 `json:"timeouts"`       // ended by the request timeout or the deadline of the context, sent or not
	Cancelled      uint64 `json:"cancelled"`      // ended because the context was cancelled, sent or not
	ConnectionLost uint64 `json:"connectionLost"` // ended with the connection, by its loss or by Close
	NotSent        uint64 `json:"notSent"`        // refused here for another reason: a limit, or what the request asks for
	Invalid        uint64 `json:"invalid"`        // an answer that could not be used ([ErrInvalidAnswer]), or that has more than a limit of the client takes ([ErrLimit])
	// AnswerTime is how long the answers took, those with an error code included.
	AnswerTime Latency `json:"answerTime"`

	Pending       int   `json:"pending"`       // requests waiting now
	Subscriptions int   `json:"subscriptions"` // now
	Handles       int   `json:"handles"`       // open symbol handles now
	Memory        int64 `json:"memory"`        // bytes counted against [Limits].Memory now
}

// addCounters adds what only grows. It stays when a connection has ended.
func (s *Stats) addCounters(o Stats) {
	s.Requests += o.Requests
	s.Answers += o.Answers
	s.Notifications += o.Notifications
	s.SamplesLost += o.SamplesLost
	s.Malformed += o.Malformed
	s.Unmatched += o.Unmatched
	s.Compatibility += o.Compatibility
	s.LogDropped += o.LogDropped
	s.Pruned += o.Pruned
	s.PruneFailed += o.PruneFailed
	s.DeviceErrors += o.DeviceErrors
	s.Timeouts += o.Timeouts
	s.Cancelled += o.Cancelled
	s.ConnectionLost += o.ConnectionLost
	s.NotSent += o.NotSent
	s.Invalid += o.Invalid
	s.AnswerTime.add(o.AnswerTime)
}

var latencyBounds = [...]time.Duration{
	time.Millisecond, 2 * time.Millisecond, 5 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond, 50 * time.Millisecond,
	100 * time.Millisecond, 200 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 5 * time.Second,
}

// LatencyBounds returns the upper bounds of the buckets of a [Latency] but the last,
// each included: 1, 2 and 5 of each power of ten from 1 ms to 5 s. They are the same in
// every version of a major release.
func LatencyBounds() []time.Duration { return slices.Clone(latencyBounds[:]) }

// Latency is how long something took, as a histogram with fixed buckets and no labels.
// It is measured from the call until the answer is given to it, so it has the time in the
// queue of the client and on the network, and not only that of the device.
type Latency struct {
	Count uint64        `json:"count"`
	Sum   time.Duration `json:"sum"` // of all of them, in nanoseconds
	// Buckets has how many took up to each of [LatencyBounds] and more than the one
	// before, and at last how many took longer than all. They add up to Count.
	Buckets [len(latencyBounds) + 1]uint64 `json:"buckets"`
}

func (l *Latency) add(o Latency) {
	l.Count += o.Count
	l.Sum += o.Sum
	for i, n := range o.Buckets {
		l.Buckets[i] += n
	}
}

// latency counts a [Latency] without a lock.
type latency struct {
	count, sum atomic.Uint64
	buckets    [len(latencyBounds) + 1]atomic.Uint64
}

func (l *latency) observe(d time.Duration) {
	d = max(d, 0)
	i, _ := slices.BinarySearch(latencyBounds[:], d)
	l.buckets[i].Add(1)
	l.sum.Add(uint64(d))
	l.count.Add(1)
}

// load reads the buckets first, so that Count is never less than their sum says.
func (l *latency) load() Latency {
	var s Latency
	for i := range l.buckets {
		s.Buckets[i] = l.buckets[i].Load()
		s.Count += s.Buckets[i]
	}
	s.Sum = time.Duration(min(l.sum.Load(), math.MaxInt64))
	return s
}

// ended counts how a request ended that began at start.
func (c *Client) ended(start time.Time, oneWay bool, err error) {
	_, code := errors.AsType[adscodec.ReturnCode](err)
	switch {
	case err == nil && oneWay: // it has no answer
	case err == nil:
		c.stats.answerTime.observe(time.Since(start))
	case code && !errors.Is(err, ErrNotSent):
		c.stats.deviceErrors.Add(1)
		c.stats.answerTime.observe(time.Since(start))
	case errors.Is(err, ErrTimeout):
		c.stats.timeouts.Add(1)
	case errors.Is(err, context.Canceled):
		c.stats.cancelled.Add(1)
	case errors.Is(err, ErrConnectionLost), errors.Is(err, ErrClosed):
		c.stats.connectionLost.Add(1)
	case errors.Is(err, ErrNotSent):
		c.stats.notSent.Add(1)
	default:
		c.stats.invalid.Add(1)
	}
}

// addGauges adds what is in use now. The handles of a connection that ended are not.
func (s *Stats) addGauges(o Stats, connected bool) {
	s.Pending += o.Pending
	s.Subscriptions += o.Subscriptions
	if connected {
		s.Handles += o.Handles
	}
	s.Memory += o.Memory
}

type counters struct {
	requests, answers, notifications, lost, malformed, unmatched, compatibility, pruned, pruneFailed atomic.Uint64
	deviceErrors, timeouts, cancelled, connectionLost, notSent, invalid                              atomic.Uint64
	answerTime                                                                                       latency
}

// Stats returns the counters. They stay readable after Close.
func (c *Client) Stats() Stats {
	s := Stats{
		Requests: c.stats.requests.Load(), Answers: c.stats.answers.Load(), Notifications: c.stats.notifications.Load(),
		SamplesLost: c.stats.lost.Load(), Malformed: c.stats.malformed.Load(), Unmatched: c.stats.unmatched.Load(),
		Compatibility: c.stats.compatibility.Load(), LogDropped: c.log.Dropped(), Memory: c.memory.Load(),
		Pruned: c.stats.pruned.Load(), PruneFailed: c.stats.pruneFailed.Load(),
		DeviceErrors: c.stats.deviceErrors.Load(), Timeouts: c.stats.timeouts.Load(), Cancelled: c.stats.cancelled.Load(),
		ConnectionLost: c.stats.connectionLost.Load(), NotSent: c.stats.notSent.Load(), Invalid: c.stats.invalid.Load(),
		AnswerTime: c.stats.answerTime.load(),
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s.Pending, s.Subscriptions, s.Handles = len(c.pending), len(c.subs), c.handles
	return s
}

// maxLogText is how many bytes of the text of an error a log record has.
const maxLogText = 256

// logText makes the text of an error fit for a log record. An error can quote what a
// device sent, such as a name: whatever handler writes the record, it gets no control
// character, nothing that changes the direction of text and no bytes that are no
// UTF-8, but their escapes, and maxLogText bytes at most.
func logText(s string) string {
	plain := len(s) <= maxLogText
	for _, r := range s {
		plain = plain && r != utf8.RuneError && unicode.IsPrint(r)
	}
	if plain {
		return s
	}
	var b strings.Builder
	for i, r := range s {
		if b.Len() > maxLogText-len("\\U0010ffff")-len("…") {
			b.WriteString("…")
			break
		}
		switch {
		case r == utf8.RuneError:
			_, size := utf8.DecodeRuneInString(s[i:])
			if size != 1 { // the character itself, and no broken byte
				b.WriteString(`\ufffd`)
				continue
			}
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r < 0x10000:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	return b.String()
}

// record is a log record made of values the client owns.
type record struct {
	level             slog.Level
	msg, kind, reason string
	router, local     string
	suppressed        uint64
}

func (r record) write(l *slog.Logger) {
	attrs := []slog.Attr{slog.String("router", r.router), slog.String("local", r.local)}
	if r.kind != "" {
		attrs = append(attrs, slog.String("kind", r.kind))
	}
	if r.reason != "" {
		attrs = append(attrs, slog.String("reason", logText(r.reason)))
	}
	if r.suppressed > 0 {
		attrs = append(attrs, slog.Uint64("suppressed", r.suppressed))
	}
	l.LogAttrs(context.Background(), r.level, "ads client: "+r.msg, attrs...)
}

func (c *Client) logEvent(level slog.Level, msg, reason string) {
	if c.log != nil {
		c.log.Put(record{level: level, msg: msg, reason: reason, router: c.remote, local: c.local.String()})
	}
}

// count counts a dropped frame or sample, and logs it at a limited rate.
func (c *Client) count(n *atomic.Uint64, kind string, err error) {
	n.Add(1)
	if c.log == nil {
		return
	}
	if ok, suppressed := c.allow(kind); ok {
		c.log.Put(record{slog.LevelWarn, "dropped", kind, err.Error(), c.remote, c.local.String(), suppressed})
	}
}

// allow reports whether a record of this kind is logged now, and how many were not.
func (c *Client) allow(kind string) (ok bool, suppressed uint64) {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	return c.limit.Allow(kind, time.Now())
}

func (c *Client) logRelease(err error) {
	c.logEvent(slog.LevelWarn, "not released on the device", err.Error())
}
