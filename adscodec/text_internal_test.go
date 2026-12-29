// SPDX-License-Identifier: MIT

package adscodec

import (
	"math/rand/v2"
	"testing"
	"unicode/utf16"
)

// The text of a WSTRING is what utf16.Decode makes of its units up to the first zero,
// also for halves of pairs alone and in the wrong order, and a text of one letter takes
// no memory: a value of many short texts allocates for them what its bytes say.
func TestTextOfUTF16(t *testing.T) {
	want := func(units []uint16) string {
		for i, u := range units {
			if u == 0 {
				units = units[:i]
				break
			}
		}
		return string(utf16.Decode(units))
	}
	bytesOf := func(units []uint16) (b []byte) {
		for _, u := range units {
			b = le.AppendUint16(b, u)
		}
		return b
	}
	cases := [][]uint16{
		nil, {0}, {'a'}, {'a', 0}, {'a', 'b'}, {0x7f}, {0x80}, {0xe9, 0}, {0x20ac, 'x'},
		{0xd83d, 0xde00}, {0xd83d}, {0xde00}, {0xde00, 0xd83d}, {0xd83d, 'a'}, {0xd83d, 0xd83d, 0xde00},
		{0xd83d, 0}, {'a', 0, 'b'}, {0xdbff, 0xdfff}, {0xd800, 0xdc00}, {0xffff}, {0xfffd},
	}
	r := rand.New(rand.NewPCG(1, 2))
	some := []uint16{0, 'a', 0x7f, 0x80, 0x7ff, 0x800, 0xd7ff, 0xd800, 0xdbff, 0xdc00, 0xdfff, 0xe000, 0xffff}
	for range 20000 {
		units := make([]uint16, r.IntN(6))
		for i := range units {
			if units[i] = some[r.IntN(len(some))]; r.IntN(4) == 0 {
				units[i] = uint16(r.Uint32())
			}
		}
		cases = append(cases, units)
	}
	for _, units := range cases {
		if got, want := fromUTF16(bytesOf(units)), want(units); got != want {
			t.Fatalf("% x: %q, want %q", units, got, want)
		}
	}
	// Half a unit at the end, which no type of a device has, is not looked at.
	if got := fromUTF16([]byte{'a', 0, 'b'}); got != "a" {
		t.Errorf("%q", got)
	}
	one, two, wide := []byte{'a', 0, 0, 0}, []byte{'a', 0, 'b', 0, 0, 0}, []byte{'a'}
	for name, tt := range map[string]struct {
		f    func() string
		want float64
	}{
		"a letter of a WSTRING":    {func() string { return fromUTF16(one) }, 0},
		"two letters of a WSTRING": {func() string { return fromUTF16(two) }, 1},
		"a letter of a STRING":     {func() string { return fromLatin1(wide) }, 0},
		"two letters of a STRING":  {func() string { return fromLatin1(two[:3:3]) }, 1},
	} {
		var kept string
		if n := testing.AllocsPerRun(100, func() { kept = tt.f() }); n != tt.want || kept == "" {
			t.Errorf("%s: %v allocations, and %v are needed: %q", name, n, tt.want, kept)
		}
	}
	if got := fromLatin1([]byte{0xe9}); got != "é" {
		t.Errorf("%q", got)
	}
}
