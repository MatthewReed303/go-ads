// SPDX-License-Identifier: MIT

package adsserial

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sync/atomic"
)

// Counters counts what the connections with it in their [Config] do. The zero value is
// ready, and one can be in several configurations. Nothing in it has a label.
type Counters struct {
	connections, lost, sent, repeats, unconfirmed, received, duplicates, discarded, resets atomic.Uint64
}

// Stats is what a [Counters] has counted.
type Stats struct {
	Connections uint64 `json:"connections"` // times that the port was taken over; for a session or a listener, those after the first are made again
	Lost        uint64 `json:"lost"`        // of them, ended by the line or the other end and not by a Close
	Sent        uint64 `json:"sent"`        // data frames that the other end confirmed
	Repeats     uint64 `json:"repeats"`     // times that a data frame was sent again
	Unconfirmed uint64 `json:"unconfirmed"` // data frames that were given up: each ended its connection
	Received    uint64 `json:"received"`    // data frames given to the client or the server
	Duplicates  uint64 `json:"duplicates"`  // data frames that came again: confirmed, and not given on
	Discarded   uint64 `json:"discarded"`   // frames of other addresses, and data frames with a number that was not expected or without room
	Resets      uint64 `json:"resets"`      // reset frames of the other end
}

// Stats returns the counters. A nil Counters has none.
func (m *Counters) Stats() Stats {
	if m == nil {
		return Stats{}
	}
	return Stats{Connections: m.connections.Load(), Lost: m.lost.Load(), Sent: m.sent.Load(), Repeats: m.repeats.Load(), Unconfirmed: m.unconfirmed.Load(),
		Received: m.received.Load(), Duplicates: m.duplicates.Load(), Discarded: m.discarded.Load(), Resets: m.resets.Load()}
}

// observe counts a connection, and writes its two records on a goroutine of its own: a
// logger that is slow delays them and nothing else.
func (c *conn) observe() {
	m, l := c.cfg.Counters, c.cfg.Logger
	m.connections.Add(1)
	go func() {
		if l != nil {
			l.LogAttrs(context.Background(), slog.LevelInfo, "ads over a serial line: opened")
		}
		<-c.done
		level, cause := slog.LevelWarn, "line"
		switch {
		case errors.Is(c.cause, net.ErrClosed):
			level, cause = slog.LevelInfo, "closed"
		case errors.Is(c.cause, ErrNoAcknowledge):
			cause = "no acknowledgement"
		case errors.Is(c.cause, ErrTooLong):
			cause = "frame too long"
		}
		if cause != "closed" {
			m.lost.Add(1)
		}
		if l != nil {
			l.LogAttrs(context.Background(), level, "ads over a serial line: closed", slog.String("cause", cause))
		}
	}()
}
