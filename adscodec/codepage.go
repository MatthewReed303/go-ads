// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"
)

// CodePage is how a device writes names, comments and attributes in its symbol and
// type tables, and reads names in requests. It is no matter of values: see
// [Types.WithUTF8Strings].
//
// This package knows the code pages below, and 0 of a device that is too old to
// report one: that is Latin-1. With any other, only ASCII is certain. Text is then
// decoded with U+FFFD for each other byte, so that the rest of an entry can be used,
// and text that is not ASCII is not encoded: [ErrUnsupportedType].
type CodePage uint32

const (
	// CodePageWindows1252 is Windows-1252, as Windows converts it: the five bytes
	// without a character are the control characters with their number.
	CodePageWindows1252 CodePage = 1252
	// CodePageASCII is ASCII. Another byte is an error: [ErrMalformed].
	CodePageASCII CodePage = 20127
	// CodePageUTF8 is UTF-8.
	CodePageUTF8 CodePage = 65001
	// CodePageUnknown is no code page of Windows: the device does not let anyone ask.
	CodePageUnknown CodePage = 1<<32 - 1
)

// windows1252 has the characters of the bytes 0x80 to 0x9F. The others are as in
// Latin-1.
var windows1252 = [32]rune{
	0x20AC, 0x81, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021, 0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0x8D, 0x017D, 0x8F,
	0x90, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014, 0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0x9D, 0x017E, 0x0178,
}

// windows1252Byte returns the byte from 0x80 to 0x9F that Windows-1252 has for a character.
func windows1252Byte(r rune) (byte, bool) {
	for i := range byte(len(windows1252)) {
		if windows1252[i] == r {
			return 0x80 + i, true
		}
	}
	return 0, false
}

// EncodeName encodes the name of a symbol, a type or a method for a request, with the
// zero byte that ends it.
func (p CodePage) EncodeName(name string) ([]byte, error) {
	if strings.ContainsRune(name, 0) {
		return nil, fmt.Errorf("%w: %q has a zero byte", ErrValue, name)
	}
	b, err := p.encode(name)
	if err != nil {
		return nil, err
	}
	return append(b, 0), nil
}

// DecodeName decodes a name from a request, up to the first zero byte if there is one.
func (p CodePage) DecodeName(b []byte) (string, error) {
	b, _, _ = bytes.Cut(b, []byte{0})
	return p.decode(b)
}

// AppendSymbol is [Symbol.Append] with this code page.
func (p CodePage) AppendSymbol(b []byte, s Symbol) ([]byte, error) { return s.append(b, p) }

// AppendDataType is [DataType.Append] with this code page.
func (p CodePage) AppendDataType(b []byte, t DataType) ([]byte, error) { return t.append(b, 0, 0, p) }

func (p CodePage) encode(s string) ([]byte, error) {
	switch {
	case ascii(s):
		return []byte(s), nil
	case !utf8.ValidString(s):
		return nil, fmt.Errorf("%w: %q is no valid UTF-8", ErrValue, s)
	}
	switch p {
	case CodePageUTF8:
		return []byte(s), nil
	case 0:
		return latin1(s)
	case CodePageWindows1252:
		out := make([]byte, 0, len(s))
		for _, r := range s {
			if c, ok := windows1252Byte(r); ok {
				out = append(out, c)
				continue
			}
			if r < 0 || r > 0xFF || r >= 0x80 && r < 0xA0 {
				return nil, fmt.Errorf("%w: %q is not Windows-1252", ErrValue, s)
			}
			out = append(out, byte(r))
		}
		return out, nil
	case CodePageASCII:
		return nil, fmt.Errorf("%w: %q is not ASCII", ErrValue, s)
	}
	return nil, fmt.Errorf("%w: %q %v", ErrUnsupportedType, s, p)
}

// shown is the beginning of a text of a device for an error: quoted with %q, it has
// escapes in place of what cannot be printed, and it stays short.
func shown(b []byte) []byte { return b[:min(len(b), 32)] }

func (p CodePage) decode(b []byte) (string, error) {
	switch {
	case ascii(string(b)):
	case p == 0:
		return fromLatin1(b), nil
	case p == CodePageASCII:
		return "", malformed("text %q is not ASCII", shown(b))
	case p != CodePageUTF8:
		var out strings.Builder
		for _, c := range b {
			r := rune(c)
			switch {
			case c < utf8.RuneSelf || p == CodePageWindows1252 && c >= 0xA0:
			case p == CodePageWindows1252:
				r = windows1252[c-0x80]
			default:
				r = utf8.RuneError
			}
			out.WriteRune(r)
		}
		return out.String(), nil
	case !utf8.Valid(b):
		return "", malformed("text %q is no valid UTF-8", shown(b))
	}
	return string(b), nil
}

// undecoded reports whether a name had a character that its code page did not tell.
// Two such names can look alike.
func undecoded(name string) bool { return strings.ContainsRune(name, utf8.RuneError) }

// String names a code page in an error.
func (p CodePage) String() string {
	if p == CodePageUnknown {
		return "for a device that does not tell its code page"
	}
	return fmt.Sprintf("with code page %d", uint32(p))
}
