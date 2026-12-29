// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// taken is a log handler that keeps the attributes as they are given to it: it escapes
// nothing, as a handler of an application may.
type taken struct {
	slog.Handler
	attrs map[string]string
}

func (taken) Enabled(context.Context, slog.Level) bool { return true }

func (h taken) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool {
		h.attrs[a.Key] = a.Value.String()
		return true
	})
	return nil
}

// The text of an error can have what a device sent. A log record has it without
// control characters, without bytes that are no UTF-8, and with a limit.
func TestLogText(t *testing.T) {
	for in, want := range map[string]string{
		"": "",
		"read 192.0.2.10.1.1:851: ads: symbol not found (0x710)": "read 192.0.2.10.1.1:851: ads: symbol not found (0x710)",
		"Stra\u00dfe \u4e16\u754c":                               "Stra\u00dfe \u4e16\u754c",
		"a\nb\rc\x00d\x1b[31m":                                   `a\u000ab\u000dc\u0000d\u001b[31m`,
		"name\u202egnp.exe":                                      `name\u202egnp.exe`,
		"broken \xff\xfe byte":                                   `broken \xff\xfe byte`,
		"the character \ufffd":                                   `the character \ufffd`,
		"a seal \U000e0001 and \x7f":                             `a seal \U000e0001 and \u007f`,
	} {
		if got := logText(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	for _, long := range []string{strings.Repeat("a", 10_000), strings.Repeat("\x00", 10_000), strings.Repeat("\U000e0001", 10_000), strings.Repeat("\u4e16", 10_000)} {
		got := logText(long)
		if len(got) > maxLogText || !strings.HasSuffix(got, "…") || !utf8.ValidString(got) {
			t.Errorf("%d bytes of %q…: %d bytes", len(long), long[:4], len(got))
		}
	}
	// As a record: whatever the handler does with it.
	h := taken{slog.DiscardHandler, map[string]string{}}
	hostile := fmt.Errorf("symbol %s: %w", "Main.x\r\nlevel=ERROR msg=\"all is lost\" \x1b[2J"+strings.Repeat("\u202e", 500), errors.New("size 0"))
	record{level: slog.LevelWarn, msg: "dropped", kind: "malformed", reason: hostile.Error(), router: "192.0.2.10:48898", local: "192.0.2.20.1.1:33000"}.write(slog.New(h))
	reason := h.attrs["reason"]
	if reason == "" || len(reason) > maxLogText || !strings.HasPrefix(reason, `symbol Main.x\u000d\u000alevel=ERROR`) {
		t.Errorf("%q", reason)
	}
	for _, r := range reason {
		if !unicode.IsPrint(r) {
			t.Errorf("%q has %U", reason, r)
		}
	}
}
