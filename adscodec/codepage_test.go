// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// Every text of the tables in UTF-8. As Latin-1 the same bytes are other characters.
func TestCodePage(t *testing.T) {
	const page, euro, other = CodePageUTF8, "\u20ac", "\u00e2\u0082\u00ac"
	const windows, lost = "\u00e2\u201a\u00ac", "\ufffd\ufffd\ufffd"
	list := func(s string) []Attribute { return []Attribute{{s, s}} }
	symbol := func(s string) Symbol {
		return Symbol{Name: s, Type: s, Comment: s, Size: 2, DataType: 2, Flags: SymbolFlagAttributes, Attributes: list(s)}
	}
	typ := func(s string) DataType {
		p := Parameter{Name: s, Type: s, Comment: s, Size: 2, DataType: 2, Flags: ParameterFlagIn | ParameterFlagAttributes, Attributes: list(s)}
		return DataType{Name: s, Type: s, Comment: s, Size: 2, DataType: 2, Flags: TypeFlagDataType | TypeFlagMethods | TypeFlagAttributes | TypeFlagEnum,
			Methods: []Method{{Name: s, ReturnType: s, Comment: s, Parameters: []Parameter{p}}}, Attributes: list(s), Enum: []EnumValue{{Name: s, Value: int64(1)}},
			Members: []DataType{{Name: s, Type: s, Size: 2, DataType: 2, Flags: TypeFlagDataItem}}}
	}
	b, err := page.AppendSymbol(nil, symbol(euro))
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[CodePage]string{page: euro, 1252: windows, 0: other, 1250: lost, CodePageUnknown: lost} {
		if got, err := p.ParseSymbols(b, 1); err != nil || !reflect.DeepEqual(got, []Symbol{symbol(want)}) {
			t.Errorf("%d: %+v, %v", p, got, err)
		}
	}
	for i := range b { // one byte that no UTF-8 has
		if bad := bytes.Clone(b); bad[i] == 0xe2 {
			bad[i] = 0xff
			if s, _, err := page.ParseSymbol(bad); !errors.Is(err, ErrMalformed) && s.Attributes != nil {
				t.Errorf("byte %d: %+v, %v", i, s, err)
			}
		}
	}
	if b, err = page.AppendDataType(nil, typ(euro)); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[CodePage]string{page: euro, 1252: windows, 0: other, 1250: lost} {
		if got, err := p.ParseDataTypes(b, 1); err != nil || !reflect.DeepEqual(got, []DataType{typ(want)}) {
			t.Errorf("%d: %+v, %v", p, got, err)
		}
	}
	for i := range b {
		if bad := bytes.Clone(b); bad[i] == 0xe2 {
			bad[i] = 0xff
			if d, _, err := page.ParseDataType(bad); !errors.Is(err, ErrMalformed) && d.Methods != nil && d.Methods[0].Parameters[0].Attributes != nil && d.Attributes != nil && d.Enum != nil {
				t.Errorf("byte %d: %+v, %v", i, d, err)
			}
		}
	}
	for _, s := range []string{"\xff", "a\x00"} {
		if b, err := page.EncodeName(s); !errors.Is(err, ErrValue) {
			t.Errorf("%q: %x, %v", s, b, err)
		}
	}
	if b, err := page.EncodeName(euro); err != nil || string(b) != euro+"\x00" {
		t.Errorf("%x, %v", b, err)
	}
	if s, err := page.DecodeName([]byte(euro + "\x00x")); err != nil || s != euro {
		t.Errorf("%q, %v", s, err)
	}
	if _, err := page.DecodeName([]byte{0xff}); !errors.Is(err, ErrMalformed) {
		t.Error(err)
	}
}

// Each byte of Windows-1252 and back. The characters are those of Microsoft's table:
// https://www.unicode.org/Public/MAPPINGS/VENDORS/MICSFT/WindowsBestFit/bestfit1252.txt
func TestWindows1252(t *testing.T) {
	const high = "\u20ac\u0081\u201a\u0192\u201e\u2026\u2020\u2021\u02c6\u2030\u0160\u2039\u0152\u008d\u017d\u008f" +
		"\u0090\u2018\u2019\u201c\u201d\u2022\u2013\u2014\u02dc\u2122\u0161\u203a\u0153\u009d\u017e\u0178"
	page := CodePageWindows1252
	for i, r := range []rune(high) {
		if s, err := page.DecodeName([]byte{byte(0x80 + i)}); err != nil || s != string(r) {
			t.Errorf("%#x: %q, %v", 0x80+i, s, err)
		}
	}
	for c := 1; c < 256; c++ {
		s, err := page.DecodeName([]byte{byte(c)})
		if err != nil || (c < 0x80 || c >= 0xa0) && s != string(rune(c)) {
			t.Errorf("%#x: %q, %v", c, s, err)
		}
		if b, err := page.EncodeName(s); err != nil || !bytes.Equal(b, []byte{byte(c), 0}) {
			t.Errorf("%q: %x, %v", s, b, err)
		}
	}
	for _, s := range []string{"\u0080", "\u0100", "\u4e2d"} {
		if b, err := page.EncodeName(s); !errors.Is(err, ErrValue) {
			t.Errorf("%q: %x, %v", s, b, err)
		}
	}
}

// With a code page that this package does not know, only ASCII is certain.
func TestOtherCodePages(t *testing.T) {
	for _, page := range []CodePage{1250, 1251, CodePageUnknown} {
		if b, err := page.EncodeName("Main.x"); err != nil || string(b) != "Main.x\x00" {
			t.Errorf("%v: %q, %v", page, b, err)
		}
		if b, err := page.EncodeName("\u00e9"); !errors.Is(err, ErrUnsupportedType) {
			t.Errorf("%v: %x, %v", page, b, err)
		}
		if s, err := page.DecodeName([]byte{'a', 0xe9}); err != nil || s != "a\ufffd" {
			t.Errorf("%v: %q, %v", page, s, err)
		}
	}
	if _, err := CodePageASCII.EncodeName("\u00e9"); !errors.Is(err, ErrValue) {
		t.Error(err)
	}
	if _, err := CodePageASCII.DecodeName([]byte{0xe9}); !errors.Is(err, ErrMalformed) {
		t.Error(err)
	}
	// Names that look alike because of that name nothing.
	types, err := NewTypes([]DataType{{Name: "T\ufffd", Type: "E", DataType: 2, Size: 2}, {Name: "E", Type: "INT", DataType: 2, Size: 2, Flags: TypeFlagEnum,
		Enum: []EnumValue{{Name: "\ufffd", Value: int64(1)}, {Name: "b", Value: int64(2)}}}}, TypeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := types.Lookup("T\ufffd"); ok {
		t.Error("found a type by a name that is not known")
	}
	if b, err := types.Encode("E", "\ufffd"); err == nil {
		t.Errorf("%x", b)
	}
	if b, err := types.Encode("E", "b"); err != nil || !bytes.Equal(b, []byte{2, 0}) {
		t.Errorf("%x, %v", b, err)
	}
}

// The error for a text that is not in its code page quotes its beginning: no control
// character of a device, and no more than a few bytes of it.
func TestErrorOfTextIsShort(t *testing.T) {
	text := append([]byte("ok\r\n\x1b[2J\xff"), bytes.Repeat([]byte{0xfe}, 10_000)...)
	for _, page := range []CodePage{CodePageASCII, CodePageUTF8} {
		_, err := page.decode(text)
		if err == nil || len(err.Error()) > 300 || strings.ContainsAny(err.Error(), "\r\n\x1b") || !strings.Contains(err.Error(), `ok\r\n\x1b[2J\xff`) {
			t.Errorf("%v: %d bytes: %q", page, len(fmt.Sprint(err)), fmt.Sprint(err)[:min(len(fmt.Sprint(err)), 120)])
		}
	}
}
