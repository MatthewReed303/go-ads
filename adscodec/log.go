// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"fmt"
	"time"
)

// PortLog is the AMS port of the logger of TwinCAT.
const PortLog uint16 = 100

// Index group and offset of the live messages of the logger (AMS port
// [PortLog]), for a notification with a [LogEntry] in each sample. They are known
// from other open source projects, and the subscription from recordings.
const (
	GroupLog  uint32 = 1
	OffsetLog uint32 = 0xFFFF
)

// LogKind is a set of properties of a [LogEntry]. Unknown bits are kept.
type LogKind uint32

// Kinds of an entry. Beckhoff's PLC library has all but the last as ADSLOG_MSGTYPE.
const (
	LogHint       LogKind = 0x01
	LogWarning    LogKind = 0x02
	LogError      LogKind = 0x04
	LogFile       LogKind = 0x10 // ADSLOG_MSGTYPE_LOG
	LogMessageBox LogKind = 0x20 // ADSLOG_MSGTYPE_MSGBOX: a window on the device
	LogResource   LogKind = 0x40
	LogString     LogKind = 0x80
	LogUTF8       LogKind = 0x1000 // the text is UTF-8; tcads-rs is the only source
)

const (
	logEntryLen   = 36
	logSenderLen  = 16
	logLineLen    = 52
	logLineSender = 20
	logFormat     = "%s\x00"
)

// LogEntry is a message of the logger.
type LogEntry struct {
	Time   time.Time
	Kind   LogKind
	Port   uint16 // of the sender
	Sender []byte // its name
	Text   []byte // UTF-8 with [LogUTF8], and otherwise in the code page of the device
}

// ParseLogEntry decodes an entry. The text ends at its first zero byte, and with the entry
// when there is none: a sample can be longer than the text, or cut where the subscription
// ends. The length in the entry is not used. ads-async reports that TwinCAT gives a wrong one
// with a text near 255 bytes and longer.
func ParseLogEntry(b []byte) (LogEntry, error) {
	if len(b) < logEntryLen {
		return LogEntry{}, malformed("log entry of %d bytes, want %d or more", len(b), logEntryLen)
	}
	sender, _, _ := bytes.Cut(b[16:16+logSenderLen], []byte{0})
	text, _, _ := bytes.Cut(b[logEntryLen:], []byte{0})
	return LogEntry{timeOfFile(le.Uint64(b)), LogKind(le.Uint32(b[8:])), le.Uint16(b[12:]), bytes.Clone(sender), bytes.Clone(text)}, nil
}

// Append appends the encoded entry, the text with a zero byte that its length does not count. A longer name of
// the sender is cut. A text of more bytes than its length of 32 bits can say is an error,
// with [ErrMalformed], and nothing is appended.
func (e LogEntry) Append(b []byte) ([]byte, error) { return e.append(b, uint64(len(e.Text))) }

// append is Append for a text of n bytes.
func (e LogEntry) append(b []byte, n uint64) ([]byte, error) {
	size, err := fits32(n, "bytes of text")
	if err != nil {
		return nil, err
	}
	b = le.AppendUint64(b, fileTime(e.Time))
	b = le.AppendUint32(b, uint32(e.Kind))
	b = le.AppendUint32(b, uint32(e.Port))
	var sender [logSenderLen]byte
	copy(sender[:logSenderLen-1], e.Sender)
	b = append(b, sender[:]...)
	b = le.AppendUint32(b, size)
	return append(append(b, e.Text...), 0), nil
}

// LogLine is a message for the logger to take. It goes to the logger as a
// notification, which has no answer. The layout is known from tcads-rs only.
type LogLine struct {
	Time   time.Time
	Kind   LogKind
	Sender string // at most 19 bytes
	Text   string // at most [MaxLogText] bytes
}

// MaxLogText is the most bytes of the text of a [LogLine]. It is a limit of this
// package: what a device takes is not known.
const MaxLogText = 1024

// Append appends the data of the notification. The text is sent as the argument
// of the format "%s", so that nothing in it is taken for a format. Text must be
// ASCII, or UTF-8 with [LogUTF8].
func (l LogLine) Append(b []byte) ([]byte, error) {
	text := len(l.Text)
	switch {
	case len(l.Sender) >= logLineSender || !plainText(l.Sender):
		return nil, fmt.Errorf("%w: a sender of a log line has fewer than %d ASCII characters", ErrValue, logLineSender)
	case text > MaxLogText || bytes.IndexByte([]byte(l.Text), 0) >= 0:
		return nil, fmt.Errorf("%w: a text of a log line has no zero byte, and at most %d bytes", ErrValue, MaxLogText)
	case l.Kind&LogUTF8 == 0 && !plainText(l.Text):
		return nil, fmt.Errorf("%w: a text with other characters than ASCII needs LogUTF8", ErrValue)
	}
	texts := len(logFormat) + text + 1
	b = le.AppendUint32(b, uint32(logLineLen-4+texts))
	b = le.AppendUint32(b, 0) // no stamps, which tells it from other notifications
	b = le.AppendUint64(b, fileTime(l.Time))
	b = le.AppendUint64(b, 0)
	b = le.AppendUint32(b, uint32(texts))
	b = le.AppendUint32(b, uint32(l.Kind))
	var sender [logLineSender]byte
	copy(sender[:], l.Sender)
	b = append(append(b, sender[:]...), logFormat...)
	return append(append(b, l.Text...), 0), nil
}

func plainText(s string) bool {
	for i := range len(s) {
		if s[i] == 0 || s[i] > 0x7E {
			return false
		}
	}
	return true
}

// ParseLogLine decodes the data of such a notification: the format as it was
// sent, and the argument for it, both without their zero byte.
func ParseLogLine(b []byte) (line LogLine, format, argument []byte, err error) {
	if len(b) < logLineLen || uint64(le.Uint32(b))+4 != uint64(len(b)) || le.Uint32(b[4:]) != 0 {
		return line, nil, nil, malformed("log line with a wrong length, or with stamps")
	}
	if n := le.Uint32(b[24:]); uint64(n)+logLineLen != uint64(len(b)) {
		return line, nil, nil, malformed("log line with texts of %d bytes, and %d are there", n, len(b)-logLineLen)
	}
	parts := bytes.SplitN(b[logLineLen:], []byte{0}, 3)
	if len(parts) != 3 || len(parts[2]) > 0 {
		return line, nil, nil, malformed("log line without two texts that each end with a zero byte")
	}
	sender, _, _ := bytes.Cut(b[32:logLineLen], []byte{0})
	line = LogLine{Time: timeOfFile(le.Uint64(b[8:])), Kind: LogKind(le.Uint32(b[28:])), Sender: string(sender)}
	return line, bytes.Clone(parts[0]), bytes.Clone(parts[1]), nil
}
