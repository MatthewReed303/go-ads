// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"fmt"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// Log is the logger of a TwinCAT device, on AMS port [adscodec.PortLog]. This is
// experimental: the layouts come from the source of other implementations. Only the
// subscription was seen in a recording, and no message.
type Log struct{ d *Device }

// Log returns the logger of the device with a NetID. It sends nothing.
func (c *Client) Log(id ams.NetID) *Log {
	return &Log{c.Device(ams.Addr{NetID: id, Port: adscodec.PortLog})}
}

// LogMessage is what [Log.Subscribe] gives to its handler.
type LogMessage struct {
	adscodec.LogEntry
	Err  error  // the sample is no message that can be read; there is no entry then
	Lost uint64 // messages dropped between the last one and this one
}

// logEntryLen is the length of a sample that the engineering tools of TwinCAT ask for.
const logEntryLen = 1 << 10

// Subscribe calls handler with every message that the logger gets from now on. The rules
// for the handler are those of [Device.Subscribe]. Messages can hold names and values of
// the application.
func (l *Log) Subscribe(ctx context.Context, handler func(LogMessage)) (*Subscription, error) {
	// The mode and the cycle are those of the engineering tools, as recorded.
	r := SubscribeRequest{Group: adscodec.GroupLog, Offset: adscodec.OffsetLog, Length: logEntryLen, Mode: adscodec.TransCyclic, noCycle: true}
	if handler == nil {
		return l.d.Subscribe(ctx, r, nil)
	}
	return l.d.Subscribe(ctx, r, func(s Sample) {
		e, err := adscodec.ParseLogEntry(s.Data)
		if err != nil {
			err = fmt.Errorf("log %s: %w: %w", l.d.addr, ErrInvalidAnswer, err)
		}
		handler(LogMessage{e, err, s.Lost})
	})
}

// Write sends a line to the logger. The logger does not answer: without an error the
// line was given to the connection, and nobody knows whether the logger took it. The
// time is that of this computer when it is zero. A kind with [adscodec.LogMessageBox]
// opens a window on the device.
func (l *Log) Write(ctx context.Context, line adscodec.LogLine) error {
	const op = "write to the log"
	if line.Time.IsZero() {
		line.Time = time.Now()
	}
	b, err := line.Append(nil)
	if err != nil {
		return fmt.Errorf("%s: %w: %w", op, ErrNotSent, err)
	}
	if err := l.d.c.tell(ctx, l.d.addr, adscodec.CmdNotification, b); err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	return nil
}
