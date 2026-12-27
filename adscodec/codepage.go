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
// [Types.WithUTF8Strings]. With every code page but [CodePageUTF8], and with 0 of a
// device that does not report one, this package takes them for Latin-1.
type CodePage uint32

// CodePageUTF8 is UTF-8.
const CodePageUTF8 CodePage = 65001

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
	if p != CodePageUTF8 {
		return latin1(s)
	}
	if !utf8.ValidString(s) {
		return nil, fmt.Errorf("%w: %q is no valid UTF-8", ErrValue, s)
	}
	return []byte(s), nil
}

func (p CodePage) decode(b []byte) (string, error) {
	if p != CodePageUTF8 {
		return fromLatin1(b), nil
	}
	if !utf8.Valid(b) {
		return "", malformed("text %q is no valid UTF-8", b)
	}
	return string(b), nil
}
