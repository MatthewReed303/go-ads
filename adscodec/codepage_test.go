// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
)

// Every text of the tables in UTF-8. As Latin-1 the same bytes are other characters.
func TestCodePage(t *testing.T) {
	const page, euro, other = CodePageUTF8, "\u20ac", "\u00e2\u0082\u00ac"
	list := func(s string) []Attribute { return []Attribute{{s, s}} }
	symbol := func(s string) Symbol {
		return Symbol{Name: s, Type: s, Comment: s, Size: 2, DataType: 2, Flags: SymbolFlagAttributes, Attributes: list(s)}
	}
	typ := func(s string) DataType {
		p := Parameter{Name: s, Type: s, Comment: s, Size: 2, DataType: 2, Flags: ParameterFlagIn | ParameterFlagAttributes, Attributes: list(s)}
		return DataType{Name: s, Type: s, Comment: s, Size: 2, DataType: 2, Flags: TypeFlagDataType | TypeFlagMethods | TypeFlagAttributes | TypeFlagEnum,
			Methods: []Method{{Name: s, ReturnType: s, Comment: s, Parameters: []Parameter{p}}}, Attributes: list(s), Enum: []EnumValue{{s, int64(1)}},
			Members: []DataType{{Name: s, Type: s, Size: 2, DataType: 2, Flags: TypeFlagDataItem}}}
	}
	b, err := page.AppendSymbol(nil, symbol(euro))
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[CodePage]string{page: euro, 1252: other, 0: other} {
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
	for p, want := range map[CodePage]string{page: euro, 1252: other} {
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
	if _, err := CodePage(1252).EncodeName(euro); !errors.Is(err, ErrValue) {
		t.Error(err)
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
