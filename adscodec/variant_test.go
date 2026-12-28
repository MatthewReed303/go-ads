// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
)

// The streams are those that Beckhoff.TwinCAT.Ads 8.0.123 wrote or read on 2026-12-27; see
// docs/STANDARDS.md.
func TestVariant(t *testing.T) {
	number := func(n byte) GUID { return GUID{0x95, 0x19, 0x07, 0x18, 15: n} }
	own := GUID{4, 3, 2, 1, 6, 5, 8, 7, 9, 10, 11, 12, 13, 14, 15, 16}
	types, err := NewTypes([]DataType{
		{Name: "INT", DataType: 2, Size: 2, GUID: number(6)}, {Name: "BOOL", Type: "BYTE", DataType: 33, Size: 1, GUID: number(0x30)}, {Name: "LREAL", DataType: 5, Size: 8},
		{Name: "ST_P", DataType: 65, Size: 4, GUID: own, Members: []DataType{{Name: "a", Type: "INT", DataType: 2, Size: 2}, {Name: "b", Type: "INT", DataType: 2, Size: 2, Offset: 2}}},
		{Name: "VARIANTTYPE", DataType: 65, Size: 24}, {Name: "T_Any", Type: "VARIANTTYPE", DataType: 65, Size: 24},
		{Name: "ST_Node", DataType: 65, Size: 32, GUID: GUID{1}, Members: []DataType{{Name: "next", Type: "POINTER TO ST_Node", DataType: 65, Size: 8}, {Name: "v", Type: "T_Any", DataType: 65, Size: 24, Offset: 8}}},
		{Name: "ST_List", DataType: 65, Size: 8, GUID: GUID{3}, Members: []DataType{{Name: "next", Type: "PLIST", DataType: 65, Size: 8}}},
		{Name: "POINTER TO ST_List", Type: "ST_List", DataType: 65, Size: 8, Flags: 1 << 23},
		{Name: "PLIST", Type: "POINTER TO ST_List", DataType: 65, Size: 8},
		{Name: "ARRAY [0..1] OF INT", Type: "INT", DataType: 2, Size: 4, GUID: GUID{2}, Dimensions: []Dimension{{Length: 2}}},
		{Name: "ARRAY [0..1] OF T_Any", Type: "T_Any", DataType: 65, Size: 48, Dimensions: []Dimension{{Length: 2}}}, {Name: "T_Anys", Type: "ARRAY [0..1] OF T_Any", DataType: 65, Size: 48},
		{Name: "ST_Huge", DataType: 65, Size: maxSize + 1, GUID: GUID{5}},
		{Name: "ST_Flags", DataType: 65, Size: 20, GUID: GUID{6}, Members: []DataType{{Name: "a", Type: "ARRAY [0..19] OF BOOL", DataType: 33, Size: 20}}},
		{Name: "ARRAY [0..19] OF BOOL", Type: "BOOL", DataType: 33, Size: 20, Dimensions: []Dimension{{Length: 20}}},
		{Name: "ST_Odd", DataType: 1000, Size: 2, GUID: GUID{4}, Members: []DataType{{Name: "a", Type: "INT", DataType: 2, Size: 2}}},
	}, TypeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	const integer, bits, structure = "95190718000000000000000000000006", "95190718000000000000000000000030", "0403020106050807090a0b0c0d0e0f10"
	const text, none = "951907180000000000000001000000", "00000000000000000000000000000000"
	for name, c := range map[string]struct {
		v      Variant
		stream string
	}{
		"nothing":       {Variant{}, none + "0000000000000000" + "0000000000000000"},
		"a text":        {Variant{Type: "STRING(5)", Value: "hello"}, text + "05" + "0600000000001e00" + "68656c6c6f000000"},
		"a longer one":  {Variant{Type: "STRING(10)", Value: "0123456789"}, text + "0a" + "0b00000000001e00" + "3031323334353637383900"},
		"a number":      {Variant{Type: "INT", Value: int64(0x1234)}, integer + "0200000000000200" + "3412000000000000"},
		"three numbers": {Variant{Type: "INT", Value: []any{int64(1), int64(2), int64(3)}, Array: true}, integer + "0600000003000200" + "0100020003000000"},
		"one in a list": {Variant{Type: "INT", Value: []any{int64(1)}, Array: true}, integer + "0200000001000200" + "0100000000000000"},
		"a bit":         {Variant{Type: "BOOL", Value: true}, bits + "0100000000000b00" + "0100000000000000"},
		"a structure":   {Variant{Type: "ST_P", Value: map[string]any{"a": int64(1), "b": int64(2)}}, structure + "0400000000004100" + "0100020000000000"},
		"two of them": {Variant{Type: "ST_P", Value: []any{map[string]any{"a": int64(1), "b": int64(2)}, map[string]any{"a": int64(1), "b": int64(2)}}, Array: true},
			structure + "0800000002004100" + "0100020001000200"},
	} {
		want, err := hex.DecodeString(c.stream)
		if err != nil {
			t.Fatal(err)
		}
		if b, err := types.EncodeVariant(c.v); err != nil || !bytes.Equal(b, want) {
			t.Errorf("%s: %x, %v, want %x", name, b, err, want)
		}
		if v, err := types.DecodeVariant(want); err != nil || !reflect.DeepEqual(v, c.v) {
			t.Errorf("%s: %+v, %v", name, v, err)
		}
	}

	// Without a table, the number of the type is enough.
	for stream, want := range map[string]Variant{
		none + "0800000000000500" + "0000000000000440":        {Type: "LREAL", Value: 2.5},
		none + "0300000003000b00" + "0100010000000000":        {Type: "BOOL", Value: []any{true, false, true}, Array: true},
		none + "0300000000001e00" + "6162000000000000":        {Type: "STRING(2)", Value: "ab"},
		integer + "02000000000002ff" + "3412000000000000":     {Type: "INT", Value: int64(0x1234)}, // whatever the flags are
		text + "00" + "0300000000001e00" + "6162000000000000": {Type: "STRING(2)", Value: "ab"},
	} {
		b, _ := hex.DecodeString(stream)
		if v, err := (*Types)(nil).DecodeVariant(b); err != nil || !reflect.DeepEqual(v, want) {
			t.Errorf("%s: %+v, %v", stream, v, err)
		}
	}

	for stream, want := range map[string]error{
		integer + "0200000000000200" + "3412":                                                                                        ErrMalformed,
		integer + "0900000000000200" + "3412000000000000":                                                                            ErrMalformed,
		integer + "0400000000000200" + "3412000000000000":                                                                            ErrMalformed,
		integer + "0400000003000200" + "3412000000000000":                                                                            ErrMalformed,
		none + "0200000000002100" + "3412000000000000":                                                                               ErrUnsupportedType,
		"09000000000000000000000000000000" + "0200000000000200" + "3412000000000000":                                                 nil, // the number is enough
		"09000000000000000000000000000000" + "0200000000004100" + "3412000000000000":                                                 ErrUnsupportedType,
		"05000000000000000000000000000000" + "0200000000004100" + "3412000000000000":                                                 ErrTypeLimit,
		none + "0100000000001e00" + "0000000000000000":                                                                               ErrUnsupportedType,
		"01000000000000000000000000000000" + "2000000000004100" + "0000000000000000000000000000000000000000000000000000000000000000": ErrUnsupportedType,
		"03000000000000000000000000000000" + "0800000002004100" + "0000000000000000":                                                 ErrMalformed,
	} {
		b, _ := hex.DecodeString(stream)
		if v, err := types.DecodeVariant(b); !errors.Is(err, want) || want != nil && v.Value != nil {
			t.Errorf("%s: %+v, %v", stream, v, err)
		}
	}
	for name, c := range map[string]struct {
		v    Variant
		want error
	}{
		"a value alone":       {Variant{Value: 1}, ErrValue},
		"no list":             {Variant{Type: "INT", Value: 1, Array: true}, ErrValue},
		"an empty list":       {Variant{Type: "INT", Value: []int{}, Array: true}, ErrValue},
		"too long a list":     {Variant{Type: "INT", Value: make([]int, 1<<16), Array: true}, ErrValue},
		"a wrong element":     {Variant{Type: "INT", Value: []any{1, "x"}, Array: true}, ErrValue},
		"an unknown type":     {Variant{Type: "ST_X", Value: 1}, ErrUnsupportedType},
		"no GUID":             {Variant{Type: "LREAL", Value: 1.5}, ErrUnsupportedType},
		"an array type":       {Variant{Type: "ARRAY [0..1] OF INT", Value: []int{1, 2}}, ErrUnsupportedType},
		"another in it":       {Variant{Type: "ST_Node", Value: 1}, ErrUnsupportedType},
		"a pointer":           {Variant{Type: "ST_List", Value: map[string]any{"next": 1}}, ErrUnsupportedType},
		"a strange type":      {Variant{Type: "ST_Odd", Value: map[string]any{"a": 1}}, ErrUnsupportedType},
		"more than there may": {Variant{Type: "STRING(1000000)", Value: make([]string, 1<<15), Array: true}, ErrTypeLimit},
	} {
		if b, err := types.EncodeVariant(c.v); !errors.Is(err, c.want) || b != nil {
			t.Errorf("%s: %x, %v", name, b, err)
		}
	}
	// The limits are for all elements together. A look at the header needs no memory for them.
	many := make([]byte, variantHeader+20*math.MaxUint16)
	many[0], many[20], many[21] = 6, 0xFF, 0xFF
	binary.LittleEndian.PutUint32(many[16:], 20*math.MaxUint16)
	if v, err := types.DecodeVariant(many); !errors.Is(err, ErrTypeLimit) || v.Value != nil {
		t.Errorf("many values: %v", err)
	}
	if err := types.CheckVariant(many); err != nil {
		t.Error(err)
	}
	if err := types.CheckVariant(many[:100]); !errors.Is(err, ErrMalformed) {
		t.Error(err)
	}
	texts, err := types.EncodeVariant(Variant{Type: "STRING(1)", Value: []string{"a", "é"}, Array: true})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := types.WithUnknownStrings().DecodeVariant(texts); !errors.Is(err, ErrUnsupportedType) || v.Value != nil {
		t.Errorf("an unknown encoding: %+v, %v", v, err)
	}
	for typ, want := range map[string]bool{"VariantType": true, "T_Any": true, "INT": false, "ST_Node": false, "nothing": false, "ARRAY [0..1] OF INT": false, "ARRAY [0..1] OF T_Any": false, "T_Anys": false} {
		if types.IsVariant(typ) != want {
			t.Error(typ)
		}
	}
}

// What is encoded can be decoded with the same limits, and what is not is refused by both.
func TestVariantLimits(t *testing.T) {
	entries := []DataType{
		{Name: "INT", DataType: 2, Size: 2, GUID: GUID{1}},
		{Name: "ST", DataType: 65, Size: 4, GUID: GUID{2}, Members: []DataType{{Name: "a", Type: "INT", DataType: 2, Size: 2}, {Name: "b", Type: "INT", DataType: 2, Size: 2, Offset: 2}}},
	}
	all := table(t, entries...)
	pair := map[string]any{"a": 1, "b": 2}
	for name, c := range map[string]struct {
		limits  TypeLimits
		v       Variant
		refused bool
	}{
		"as many bytes":      {TypeLimits{Bytes: 6}, Variant{Type: "INT", Value: []int{1, 2, 3}, Array: true}, false},
		"more bytes":         {TypeLimits{Bytes: 5}, Variant{Type: "INT", Value: []int{1, 2, 3}, Array: true}, true},
		"as many values":     {TypeLimits{Values: 3}, Variant{Type: "INT", Value: []int{1, 2, 3}, Array: true}, false},
		"more values":        {TypeLimits{Values: 2}, Variant{Type: "INT", Value: []int{1, 2, 3}, Array: true}, true},
		"as many parts":      {TypeLimits{Values: 6}, Variant{Type: "ST", Value: []any{pair, pair}, Array: true}, false},
		"more parts":         {TypeLimits{Values: 5}, Variant{Type: "ST", Value: []any{pair, pair}, Array: true}, true},
		"one of many bytes":  {TypeLimits{Bytes: 3}, Variant{Type: "ST", Value: pair}, true},
		"a text that fits":   {TypeLimits{Bytes: 4}, Variant{Type: "STRING(3)", Value: "abc"}, false},
		"a text too long":    {TypeLimits{Bytes: 4}, Variant{Type: "STRING(4)", Value: "abc"}, true},
		"texts for no table": {TypeLimits{}, Variant{Type: "STRING(4)", Value: []string{"a", "b"}, Array: true}, false},
	} {
		stream, err := all.EncodeVariant(c.v)
		if err != nil {
			t.Fatal(name, err)
		}
		types, err := NewTypes(entries, c.limits)
		if err != nil {
			t.Fatal(name, err)
		}
		if name == "texts for no table" {
			types = nil
		}
		b, encoding := types.EncodeVariant(c.v)
		_, decoding := types.DecodeVariant(stream)
		if !c.refused {
			if encoding != nil || decoding != nil || !bytes.Equal(b, stream) {
				t.Errorf("%s: %x, %v, %v", name, b, encoding, decoding)
			}
		} else if b != nil || !errors.Is(encoding, ErrTypeLimit) || !errors.Is(decoding, ErrTypeLimit) {
			t.Errorf("%s: %x, %v, %v", name, b, encoding, decoding)
		}
	}
}

func FuzzDecodeVariant(f *testing.F) {
	types, err := NewTypes([]DataType{{Name: "INT", DataType: 2, Size: 2, GUID: GUID{1}}, {Name: "ST", DataType: 65, Size: 2, GUID: GUID{2}, Members: []DataType{{Name: "a", Type: "INT", DataType: 2, Size: 2}}}}, TypeLimits{})
	if err != nil {
		f.Fatal(err)
	}
	for _, v := range []Variant{{}, {Type: "INT", Value: 1}, {Type: "STRING(5)", Value: "x"}, {Type: "ST", Value: []any{map[string]any{"a": 1}}, Array: true}} {
		b, err := types.EncodeVariant(v)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		v, err := types.DecodeVariant(b)
		if err != nil {
			return
		}
		if v.Type != "" && v.Type != "INT" && v.Type != "ST" {
			return // written with a GUID that only the device knows
		}
		again, err := types.EncodeVariant(v)
		if err != nil {
			t.Fatalf("%+v: %v", v, err)
		}
		if got, err := types.DecodeVariant(again); err != nil || !reflect.DeepEqual(got, v) {
			t.Fatalf("%+v, %v, want %+v", got, err, v)
		}
	})
}

// The limits are for a value with everything that is in its VARIANTs, and not for each one.
func TestDecodePartsLimits(t *testing.T) {
	const n = 10
	list := []DataType{
		{Name: "INT", DataType: 2, Size: 2, Flags: TypeFlagGUID, GUID: GUID{1}}, {Name: VariantType, DataType: 65, Size: 24},
		{Name: "ARRAY [1..10] OF VARIANT_", Type: VariantType, DataType: 65, Size: n * 24, Dimensions: []Dimension{{Lower: 1, Length: n}}},
		{Name: "ST_Plain", DataType: 65, Size: 200, Members: []DataType{{Name: "text", Type: "STRING(99)", DataType: 30, Size: 100}, {Name: "more", Type: "ARRAY [0..49] OF INT", DataType: 2, Offset: 100, Size: 100}}},
		{Name: "ARRAY [0..49] OF INT", Type: "INT", DataType: 2, Size: 100, Dimensions: []Dimension{{Length: 50}}}}
	words := make([]any, 100)
	for i := range words {
		words[i] = int64(i)
	}
	array := Variant{Type: "INT", Array: true, Value: words} // 100 values, 200 bytes
	whole, err := NewTypes(list, TypeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	for name, x := range map[string]struct {
		typ    string
		size   int
		limits TypeLimits
		asked  int // for the bytes of a VARIANT, before it ends
		ok     bool
	}{
		"all of it fits":        {list[2].Name, n * 24, TypeLimits{Values: 1 + n + n*100, Bytes: n * 200}, n, true},
		"one value too many":    {list[2].Name, n * 24, TypeLimits{Values: n + n*100}, n, false},
		"one byte too many":     {list[2].Name, n * 24, TypeLimits{Bytes: n*200 - 1}, n, false},
		"each alone would fit":  {list[2].Name, n * 24, TypeLimits{Bytes: 200}, 2, false},
		"without a VARIANT":     {"ST_Plain", 200, TypeLimits{Values: 1 + 1 + 1 + 50, Bytes: 200}, 0, true},
		"that, with less room":  {"ST_Plain", 200, TypeLimits{Bytes: 199}, 0, false},
		"that, and fewer parts": {"ST_Plain", 200, TypeLimits{Values: 52}, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			types, err := NewTypes(list, x.limits)
			if err != nil {
				t.Fatal(err)
			}
			data, err := whole.EncodeVariant(array)
			if err != nil {
				t.Fatal(err)
			}
			asked := 0
			_, err = types.DecodeParts(Symbol{Name: "M.v", Type: x.typ}, make([]byte, x.size), func(string) ([]byte, error) {
				asked++
				return data, nil
			})
			if asked != x.asked || (err == nil) != x.ok || err != nil && !errors.Is(err, ErrTypeLimit) {
				t.Errorf("%d asked, %v", asked, err)
			}
		})
	}
}

// A VARIANT inside a value is asked for by its name, which has each index and member.
func TestDecodeParts(t *testing.T) {
	small := DataType{Name: "ST_Small", DataType: 65, Size: 26, Members: []DataType{{Name: "v", Type: VariantType, DataType: 65, Size: 24}, {Name: "n", Type: "INT", DataType: 2, Offset: 24, Size: 2}}}
	grid := DataType{Name: "ARRAY [0..1,-1..0] OF ST_Small", Type: "ST_Small", DataType: 65, Size: 4 * 26, Dimensions: []Dimension{{Lower: 0, Length: 2}, {Lower: -1, Length: 2}}}
	types, err := NewTypes([]DataType{{Name: "INT", DataType: 2, Size: 2, Flags: TypeFlagGUID, GUID: GUID{1}}, {Name: VariantType, DataType: 65, Size: 24}, small, grid,
		{Name: "ST_Big", DataType: 65, Size: 4*26 + 24, Members: []DataType{{Name: "grid", Type: grid.Name, DataType: 65, Size: 4 * 26}, {Name: "last", Type: VariantType, DataType: 65, Offset: 4 * 26, Size: 24}}}}, TypeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	s, b := Symbol{Name: "M.big", Type: "ST_Big"}, make([]byte, 4*26+24)
	b[24], b[3*26+24] = 1, 4
	var names []string
	number := func(n int) []byte {
		b, err := types.EncodeVariant(Variant{Type: "INT", Value: int64(n)})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	v, err := types.DecodeParts(s, b, func(name string) ([]byte, error) {
		names = append(names, name)
		return number(len(names)), nil
	})
	at := func(v, n int64) any {
		return map[string]any{"v": Variant{Type: "INT", Value: v}, "n": n}
	}
	want := map[string]any{"grid": []any{[]any{at(1, 1), at(2, 0)}, []any{at(3, 0), at(4, 4)}}, "last": Variant{Type: "INT", Value: int64(5)}}
	if err != nil || !reflect.DeepEqual(v, want) {
		t.Errorf("%v, %v", v, err)
	}
	if want := []string{"M.big.grid[0,-1].v", "M.big.grid[0,0].v", "M.big.grid[1,-1].v", "M.big.grid[1,0].v", "M.big.last"}; !reflect.DeepEqual(names, want) {
		t.Errorf("%q", names)
	}
	if _, err := types.DecodeParts(s, b, func(string) ([]byte, error) { return nil, ErrMalformed }); !errors.Is(err, ErrMalformed) {
		t.Error(err)
	}
	if _, err := types.DecodeParts(s, b, func(string) ([]byte, error) { return []byte{1}, nil }); !errors.Is(err, ErrMalformed) || !strings.Contains(err.Error(), "M.big.grid[0,-1].v") {
		t.Error(err)
	}
	if _, err := types.DecodeSymbol(s, b); !errors.Is(err, ErrUnsupportedType) {
		t.Error(err)
	}
}
