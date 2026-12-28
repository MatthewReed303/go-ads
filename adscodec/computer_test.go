// SPDX-License-Identifier: MIT

package adscodec_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
)

func TestProductVersion(t *testing.T) {
	// The bytes of a test in tcads-rs.
	raw := []byte{2, 0, 3, 0, 5, 0, 0xB9, 0x0F}
	v, err := adscodec.ParseProductVersion(append(raw, 0, 0))
	if err != nil || v.String() != "3.2.4025.5" || !bytes.Equal(v.Append(nil), raw) {
		t.Errorf("%v, %v", v, err)
	}
	if _, err := adscodec.ParseProductVersion(raw[:7]); !errors.Is(err, adscodec.ErrMalformed) {
		t.Error(err)
	}
}

func TestFileTime(t *testing.T) {
	// The example is that of 1 January 1970.
	b, err := adscodec.AppendFileTime(nil, time.Unix(0, 0))
	if want := []byte{0x00, 0x80, 0x3E, 0xD5, 0xDE, 0xB1, 0x9D, 0x01}; err != nil || !bytes.Equal(b, want) {
		t.Fatalf("% x, %v", b, err)
	}
	if got, err := adscodec.ParseFileTime(b); err != nil || !got.Equal(time.Unix(0, 0)) {
		t.Error(got, err)
	}
	for _, v := range []time.Time{{}, time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC)} {
		if _, err := adscodec.AppendFileTime(nil, v); !errors.Is(err, adscodec.ErrValue) {
			t.Error(v, err)
		}
	}
	for _, b := range [][]byte{nil, b[:7], make([]byte, 8), bytes.Repeat([]byte{0xFF}, 8)} {
		if _, err := adscodec.ParseFileTime(b); !errors.Is(err, adscodec.ErrMalformed) {
			t.Errorf("% x: %v", b, err)
		}
	}
}

func TestProgramStart(t *testing.T) {
	p := adscodec.ProgramStart{Path: `C:\a.exe`, Arguments: "-v"}
	b, err := p.Append(nil)
	if err != nil || string(b) != "\x08\x00\x00\x00\x00\x00\x00\x00\x02\x00\x00\x00C:\\a.exe\x00\x00-v\x00" {
		t.Fatalf("%q, %v", b, err)
	}
	if got, err := adscodec.ParseProgramStart(b); err != nil || got != p {
		t.Errorf("%+v, %v", got, err)
	}
	for name, p := range map[string]adscodec.ProgramStart{"no path": {}, "not ASCII": {Path: "é"}, "a zero byte": {Path: "a", Arguments: "\x00"}, "long": {Path: "a", Arguments: strings.Repeat("x", adscodec.MaxProgramStart)}} {
		if _, err := p.Append(nil); !errors.Is(err, adscodec.ErrValue) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, c := range []struct {
		lengths [3]uint32
		texts   string
	}{
		{[3]uint32{1, 1, 1}, ""}, {[3]uint32{1, 1, 1}, "a\x00b\x00"}, {[3]uint32{1, 1, 1}, "a\x00b\x00c"}, {[3]uint32{0, 1, 1}, "\x00b\x00c\x00"},
		{[3]uint32{1, 1, 1}, "a\x00b\x00c\x00d"}, {[3]uint32{2, 1, 1}, "a\x00b\x00c\x00"}, {[3]uint32{1, 1, 1}, "aa\x00b\x00c\x00"}, {[3]uint32{math.MaxUint32, 1, 1}, "a\x00b\x00c\x00"},
		{[3]uint32{adscodec.MaxProgramStart + 1, 0, 0}, strings.Repeat("a", adscodec.MaxProgramStart+1) + "\x00\x00\x00"},
	} {
		var b []byte
		for _, n := range c.lengths {
			b = binary.LittleEndian.AppendUint32(b, n)
		}
		if _, err := adscodec.ParseProgramStart(append(b, c.texts...)); !errors.Is(err, adscodec.ErrMalformed) {
			t.Errorf("%d %.20q: %v", c.lengths, c.texts, err)
		}
	}
	if _, err := adscodec.ParseProgramStart(make([]byte, 11)); !errors.Is(err, adscodec.ErrMalformed) {
		t.Error(err)
	}
}

func TestClockStatistics(t *testing.T) {
	s := adscodec.ClockStatistics{Count: 1, Positive: 2, Negative: 3, MaxDifference: 4}
	for i := range s.PositiveClasses {
		s.PositiveClasses[i], s.NegativeClasses[i] = uint32(10+i), uint32(20+i)
	}
	b := s.Append(nil)
	if got, err := adscodec.ParseClockStatistics(b); err != nil || got != s || len(b) != adscodec.ClockStatisticsLen {
		t.Errorf("%+v, %v", got, err)
	}
	if _, err := adscodec.ParseClockStatistics(b[1:]); !errors.Is(err, adscodec.ErrMalformed) {
		t.Error(err)
	}
}

func TestEtherCATCommand(t *testing.T) {
	// The command with which AdsLib counts the slaves, and an answer to it.
	c := adscodec.EtherCATCommand{Type: adscodec.EtherCATAPRD}
	b := c.Append(nil)
	if !bytes.Equal(b, []byte{1, 0xFF, 0, 0, 0, 0, 4, 0, 0, 0, 0, 0, 0, 0, 0, 0}) {
		t.Errorf("% x", b)
	}
	b[2], b[7], b[14] = 3, 0x40, 3 // three slaves; a flag next to the length
	c.Position, c.Counter = 3, 3
	if got, err := adscodec.ParseEtherCATCommand(b); err != nil || got != c {
		t.Errorf("%+v, %v", got, err)
	}
	b[6] = 5
	for _, bad := range [][]byte{b, b[:15]} {
		if _, err := adscodec.ParseEtherCATCommand(bad); !errors.Is(err, adscodec.ErrMalformed) {
			t.Error(err)
		}
	}
	for c := range adscodec.EtherCATCommandType(20) {
		if want := c == 1 || c == 4 || c == 7 || c == 10; c.OnlyReads() != want {
			t.Errorf("type %d only reads: %v", c, !want)
		}
	}
}
