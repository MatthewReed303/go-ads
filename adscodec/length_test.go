// SPDX-License-Identifier: MIT

package adscodec

import (
	"math"
	"slices"
	"strings"
	"testing"
)

// sameLen compares the length of an entry with the entry: a [Symbol] or a [DataType].
func sameLen(t *testing.T, page CodePage, entry any) {
	t.Helper()
	var n uint64
	var b []byte
	var err, wrong error
	switch e := entry.(type) {
	case Symbol:
		n, err = page.SymbolLen(e)
		b, wrong = page.AppendSymbol(nil, e)
	case DataType:
		n, err = page.DataTypeLen(e)
		b, wrong = page.AppendDataType(nil, e)
	}
	if n != uint64(len(b)) || (err == nil) != (wrong == nil) {
		t.Errorf("%T with page %d: a length of %d and %v, but %d bytes and %v", entry, uint32(page), n, err, len(b), wrong)
	}
}

// The length of an entry is that of what is appended, and there is none for an entry that
// cannot be written.
func TestLenOfEntries(t *testing.T) {
	const cjk = "\u4e2d" // in UTF-8 only
	long, longer := strings.Repeat("a", math.MaxUint8), strings.Repeat("a", math.MaxUint8+1)
	comment := strings.Repeat("c", math.MaxUint16)
	about := []Attribute{{"n\u00e9", "v"}, {long, ""}}
	enum := func(values ...EnumValue) DataType {
		return DataType{Name: "E", Type: "INT", Size: 2, DataType: 2, Enum: values}
	}
	method := func(p ...Parameter) DataType {
		return DataType{Name: "FB", Methods: []Method{{Name: "M", ReturnType: "INT", Parameters: p}}}
	}
	nested := DataType{Name: "T"}
	for range maxTypeNesting + 1 {
		nested = DataType{Name: "T", Members: []DataType{nested}}
	}
	many := make([]Attribute, math.MaxUint8)
	for i := range many {
		many[i] = Attribute{long, long}
	}
	entries := []any{
		Symbol{},
		Symbol{Name: "Main.\u20ac", Type: "INT", Comment: "\u00e9", TypeGUID: GUID{1}, Attributes: about, ExtendedFlags: 1},
		Symbol{Name: "a", Flags: SymbolFlagExtended, Comment: comment},
		Symbol{Name: "a", Comment: comment + "c"},
		Symbol{Name: cjk},
		Symbol{Name: "a\xff"},
		Symbol{Name: "a", Flags: SymbolFlagAttributes},
		Symbol{Name: "a", ExtendedFlags: ExtendedFlagsUnknown},
		Symbol{Name: "a", Attributes: []Attribute{{longer, ""}}},
		Symbol{Name: "a", Attributes: []Attribute{{"", cjk}}},
		Symbol{Name: "a", Attributes: make([]Attribute, math.MaxUint16+1)},

		DataType{},
		DataType{Name: "ST", Comment: "\u00e9", GUID: GUID{1}, Dimensions: make([]Dimension, 2), Attributes: about, Targets: make([]GUID, 3), ExtendedFlags: 1,
			Members: []DataType{{Name: "a", Type: "INT", Size: 2, Comment: "\u20ac"}, enum(EnumValue{Name: "x", Value: int16(1)})}},
		DataType{Name: "T", Targets: []GUID{}, Flags: TypeFlagExtended},
		DataType{Name: cjk},
		DataType{Name: "T", Members: []DataType{{Name: cjk}}},
		DataType{Name: "T", Dimensions: make([]Dimension, math.MaxUint16+1)},
		DataType{Name: "T", Targets: make([]GUID, math.MaxUint16+1)},
		DataType{Name: "T", Flags: TypeFlagCopyMask},
		DataType{Name: "T", Attributes: []Attribute{{cjk, ""}}},
		nested,

		enum(EnumValue{Name: "a", Value: int16(1)}, EnumValue{Name: "b", Value: int16(2), Comment: "\u00e9", Attributes: about}),
		enum(EnumValue{Name: longer, Value: int16(1)}),
		enum(EnumValue{Name: "a", Value: "no number"}),
		enum(EnumValue{Name: "a", Value: int16(1), Comment: longer}),
		enum(EnumValue{Name: "a", Value: int16(1), Attributes: []Attribute{{cjk, ""}}}),
		enum(EnumValue{Name: "a", Value: int16(1), Attributes: make([]Attribute, math.MaxUint8+1)}),
		enum(EnumValue{Name: "a", Value: int16(1), Attributes: many[:127]}),
		enum(EnumValue{Name: "a", Value: int16(1), Attributes: many}),
		DataType{Name: "E", Enum: []EnumValue{{Name: "a"}}},

		DataType{Name: "FB", Flags: TypeFlagMethods, Methods: []Method{}},
		method(),
		method(Parameter{Name: "p", Type: "INT"}, Parameter{Name: "q", Type: "INT", Comment: "\u00e9", Attributes: about}),
		method(Parameter{Name: cjk}),
		method(Parameter{Name: "p", Flags: ParameterFlagAttributes}),
		method(Parameter{Name: "p", Attributes: []Attribute{{longer, ""}}}),
		method(make([]Parameter, math.MaxUint16+1)...),
		DataType{Name: "FB", Methods: []Method{{Name: cjk}}},
	}
	for _, page := range []CodePage{0, CodePageWindows1252, CodePageASCII, CodePageUTF8, CodePageUnknown} {
		written := slices.DeleteFunc(slices.Clone(entries), func(e any) bool {
			s, ok := e.(Symbol)
			if ok {
				_, err := page.SymbolLen(s)
				return err != nil
			}
			_, err := page.DataTypeLen(e.(DataType))
			return err != nil
		})
		if len(written) < 5 || len(written) == len(entries) {
			t.Errorf("page %d writes %d of %d entries", uint32(page), len(written), len(entries))
		}
		for _, e := range entries {
			sameLen(t, page, e)
		}
	}
}

// An entry whose length does not fit into the entry has none.
func TestLenOfAnEntryThatIsTooLong(t *testing.T) {
	part := DataType{Name: "m", Targets: make([]GUID, math.MaxUint16)} // a megabyte each
	whole := DataType{Name: "T", Members: make([]DataType, 4100)}
	for i := range whole.Members {
		whole.Members[i] = part
	}
	if n, err := CodePageUTF8.DataTypeLen(whole); err == nil {
		t.Errorf("a length of %d", n)
	}
	whole.Members = whole.Members[:4090]
	if n, err := CodePageUTF8.DataTypeLen(whole); err != nil || n < math.MaxUint32-10<<20 {
		t.Errorf("a length of %d, %v", n, err)
	}
}
