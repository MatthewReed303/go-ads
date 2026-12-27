// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// LogService is the logger of a device, at AMS port [adscodec.PortLog]. This is
// experimental: the layouts come from the source of other implementations.
type LogService struct {
	// Subscribe lets clients subscribe to the messages of [Server.Log]. They can hold names
	// and values of the application.
	Subscribe bool
	// Receive gets the lines that clients write. The protocol has no answer to a line: when
	// it comes while the handlers of the server are busy, or cannot be read, it is only counted.
	Receive func(context.Context, LogLine)
}

// LogLine is a line that a client wrote.
type LogLine struct {
	adscodec.LogLine // Text is empty; see the two texts below
	ConnID           uint64
	Remote           netip.AddrPort
	Source           ams.Addr // claimed by the client; with TLS, its NetID was verified
	// Format is the text, and %s in it stands for Argument. Both are what the client says: do
	// not give Format to a function of package fmt.
	Format, Argument []byte
}

// ServeLog gives clients the logger, or takes it away with a zero l. Subscriptions that
// clients have stay, without messages.
func (s *Server) ServeLog(l LogService) error {
	var none Handler
	if l.Subscribe { // the group is only for subscriptions
		none = func(context.Context, Request) ([]byte, error) { return nil, adscodec.CodeServiceNotSupported }
	}
	if err := s.serve("log", service{adscodec.GroupLog, none, none, nil}); err != nil {
		return err
	}
	s.log.mu.Lock()
	defer s.log.mu.Unlock()
	s.log.service = l
	return nil
}

// Log gives a message to the clients that subscribed to the logger. It never waits. A
// client that is slow, or subscribed with a long cycle, misses messages when more than 256
// come in between. A text that is longer than the client asked for is cut.
func (s *Server) Log(e adscodec.LogEntry) error {
	s.log.mu.Lock()
	defer s.log.mu.Unlock()
	if !s.log.service.Subscribe {
		return errors.New("ads: the server has no log for clients")
	}
	e.Sender, e.Text = slices.Clone(e.Sender), slices.Clone(e.Text[:min(len(e.Text), maxLogText)])
	s.log.kept[s.log.count%keptLogEntries] = e
	s.log.count++
	return nil
}

const (
	keptLogEntries = 256
	maxLogText     = 4 << 10
	logEntryHead   = 36
	minLogSample   = logEntryHead + 1 // a message without text
)

// logger keeps the last messages, for each subscription to take at its own pace.
type logger struct {
	mu      sync.Mutex
	service LogService
	kept    [keptLogEntries]adscodec.LogEntry
	count   uint64 // of all messages
}

// logCursor is how far a subscription is.
type logCursor struct{ next uint64 }

func (l *logger) handler() func(context.Context, LogLine) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.service.Receive
}

func (l *logger) serves(group uint32) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return group == adscodec.GroupLog && l.service.Subscribe
}

func (l *logger) follow() *logCursor {
	l.mu.Lock()
	defer l.mu.Unlock()
	return &logCursor{l.count}
}

func (l *logger) since(c *logCursor) (all []adscodec.LogEntry, lost uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n := l.count - c.next; n > keptLogEntries {
		lost = n - keptLogEntries
		c.next += lost
	}
	for ; c.next < l.count; c.next++ {
		all = append(all, l.kept[c.next%keptLogEntries])
	}
	return all, lost
}

// fitLog encodes a message in at most size bytes.
func fitLog(e adscodec.LogEntry, size int) []byte {
	e.Text = e.Text[:min(len(e.Text), size-minLogSample)]
	return e.Append(nil)
}

// logLine gives a line to the application. It returns true when that has the body.
func (c *conn) logLine(h ams.Header, receive func(context.Context, LogLine), body []byte) bool {
	line, format, argument, err := adscodec.ParseLogLine(body)
	if err != nil {
		c.h.stats.malformed.Add(1)
		return false
	}
	held := int64(h.Length)
	return c.run(h, 0, &held, func(adscodec.ReturnCode, string) {}, func(ctx context.Context) (adscodec.ReturnCode, []byte) {
		receive(ctx, LogLine{line, c.id, c.remote, h.Source, format, argument})
		return adscodec.CodeOK, nil
	})
}
