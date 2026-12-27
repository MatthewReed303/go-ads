// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestEncodeUnion(t *testing.T) {
	two := []Dimension{{1, 2}}
	ranged := item("r", "INT (1..5)", 2, 0, 2)
	types := table(t,
		structure("U", 4, item("d", "DWORD", 19, 0, 4), item("w", "WORD", 18, 0, 2), DataType{Name: "a", Type: "WORD", DataType: 18, Size: 4, Dimensions: two}),
		structure("S", 6, item("u", "U", 65, 0, 4), item("n", "INT", 2, 4, 2)),
		structure("Tail", 8, item("s", "STRING(5)", 30, 0, 6), item("d", "DWORD", 19, 0, 4)), // the alignment explains two bytes
		structure("Odd", 12, item("s", "STRING(5)", 30, 0, 6), item("d", "DWORD", 19, 0, 4)), // and not six
		structure("Pointers", 8, item("p", "POINTER TO INT", 65, 0, 8), item("n", "ULINT", 21, 0, 8)),
		structure("Bounds", 2, ranged, item("n", "INT", 2, 0, 2)),
		structure("Overlap", 6, item("a", "DINT", 3, 0, 4), item("b", "DINT", 3, 2, 4)),
		structure("Empty", 0), structure("One", 2, item("e", "Empty", 65, 0, 0), item("n", "INT", 2, 0, 2)),
	)
	for _, c := range []struct {
		typ  string
		v    any
		want string
		err  error
	}{
		{"U", map[string]any{"d": 0x01020304}, "04030201", nil},
		{"U", map[string]any{"a": []any{1, 2}}, "01000200", nil},
		{"U", map[string]any{"d": 0x00020001, "w": 1, "a": []int{1, 2}}, "01000200", nil},
		{"S", map[string]any{"u": map[string]any{"d": 1}, "n": 2}, "010000000200", nil},
		{"Tail", map[string]any{"s": "abc"}, "6162630000000000", nil},
		{"One", map[string]any{"e": map[string]any{}, "n": 2}, "0200", nil},
		{"U", map[string]any{"d": 1, "w": 2}, "", ErrValue},
		{"U", map[string]any{"w": 2}, "", ErrValue},
		{"U", map[string]any{}, "", ErrValue},
		{"U", map[string]any{"d": 1, "x": 2}, "", ErrValue},
		{"U", map[string]any{"d": "x"}, "", ErrValue},
		{"U", map[string]any{"a": []any{1}}, "", ErrValue},
		{"U", 1, "", ErrValue},
		{"Tail", map[string]any{"d": 1}, "", ErrValue},
		{"Bounds", map[string]any{"r": 9}, "", ErrValue},
		{"Odd", map[string]any{"s": "a"}, "", ErrUnsupportedType},
		{"Pointers", map[string]any{"n": 1}, "", ErrUnsupportedType},
		{"Overlap", map[string]any{"a": 0, "b": 0}, "", ErrUnsupportedType},
	} {
		b, err := types.Encode(c.typ, c.v)
		if !errors.Is(err, c.err) || err == nil && !bytes.Equal(b, unhex(t, c.want)) {
			t.Errorf("%s of %v: %x, %v", c.typ, c.v, b, err)
		}
	}
	// The members of a union count for the limits, each with its bytes.
	small, err := NewTypes(types.List(), TypeLimits{Bytes: 5})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := small.Encode("U", map[string]any{"d": 1, "w": 1}); !errors.Is(err, ErrTypeLimit) {
		t.Error(err)
	}
	if small, err = NewTypes(types.List(), TypeLimits{Values: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := small.Encode("U", map[string]any{"a": []any{1, 2}}); !errors.Is(err, ErrTypeLimit) {
		t.Error(err)
	}
	type u struct {
		D uint32
		W any
		A [2]uint16
	}
	b, err := Bind[u](types, Symbol{Name: "u", Type: "U", Size: 4})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := b.Encode(u{0x00020001, 1, [2]uint16{1, 2}}); err != nil || !bytes.Equal(got, []byte{1, 0, 2, 0}) {
		t.Errorf("%x, %v", got, err)
	}
	if _, err := b.Encode(u{W: "x"}); !errors.Is(err, ErrValue) || !strings.Contains(err.Error(), "W") && !strings.Contains(err.Error(), "w") {
		t.Error(err)
	}
}

func TestEncodePointer(t *testing.T) {
	flagged := func(name string, flags uint32) DataType {
		return DataType{Name: name, DataType: 65, Size: 8, Flags: flags}
	}
	types := table(t, flagged("I", typeFlagInterface), flagged("Moved", 1<<27), flagged("Plain", 0),
		DataType{Name: "Alias", Type: "POINTER TO INT", DataType: 65, Size: 8}, structure("S", 8, item("p", "PVOID", 65, 0, 8)),
		DataType{Name: "Ref", Type: "REFERENCE TO INT", DataType: 65, Size: 8})
	const address = 0x1122334455667788
	for typ, ok := range map[string]bool{"POINTER TO INT": true, "PVOID": true, "Alias": true, "I": true,
		"REFERENCE TO INT": false, "Ref": false, "Moved": false, "Plain": false, "S": false, "ULINT": false, "None": false} {
		b, err := types.EncodePointer(Symbol{Name: "x", Type: typ, Size: 8}, address)
		if ok && (err != nil || !bytes.Equal(b, unhex(t, "8877665544332211"))) || !ok && !errors.Is(err, ErrUnsupportedType) {
			t.Errorf("%s: %x, %v", typ, b, err)
		}
	}
	short := Symbol{Name: "x", Type: "PVOID", Size: 4}
	if b, err := types.EncodePointer(short, 0x11223344); err != nil || !bytes.Equal(b, unhex(t, "44332211")) {
		t.Errorf("%x, %v", b, err)
	}
	if _, err := types.EncodePointer(short, address); !errors.Is(err, ErrValue) {
		t.Error(err)
	}
	if short.Size = 2; true {
		if _, err := types.EncodePointer(short, 1); !errors.Is(err, ErrUnsupportedType) {
			t.Error(err)
		}
	}
	// An interface is read as an address, when a flag says that it is one.
	if v, err := types.Decode("I", unhex(t, "8877665544332211")); err != nil || v != uint64(address) {
		t.Error(v, err)
	}
	b, err := Bind[uint64](types, Symbol{Name: "x", Type: "I", Size: 8})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := b.Decode(unhex(t, "8877665544332211")); err != nil || v != address || b.Writable() == nil {
		t.Error(v, err)
	}
}

func TestParts(t *testing.T) {
	block := structure("FB", 24, item("n", "INT", 2, 8, 2), item("s", "S", 65, 10, 4), item("u", "U", 65, 16, 2))
	block.Flags = TypeFlagMethods
	types := table(t, block, structure("S", 4, item("a", "INT", 2, 0, 2), item("b", "INT", 2, 2, 2)),
		structure("U", 2, item("i", "INT", 2, 0, 2), item("w", "WORD", 18, 0, 2)),
		structure("Twice", 4, item("a", "INT", 2, 0, 2), item("a", "INT", 2, 2, 2)),
		DataType{Name: "Heir", Type: "Unknown", DataType: 65, Size: 4, Members: []DataType{item("a", "INT", 2, 2, 2)}},
		DataType{Name: "Blocks", Type: "FB", DataType: 65, Size: 48, Dimensions: []Dimension{{-1, 2}}},
		DataType{Name: "Grid", Type: "S", DataType: 65, Size: 16, Dimensions: []Dimension{{0, 2}, {5, 2}}})
	m := func(kv ...any) map[string]any {
		out := map[string]any{}
		for i := 0; i < len(kv); i += 2 {
			out[kv[i].(string)] = kv[i+1]
		}
		return out
	}
	for name, c := range map[string]struct {
		typ  string
		v    any
		want []Part
		err  error
	}{
		"a value":         {"INT", 5, []Part{{"x", 5}}, nil},
		"some members":    {"FB", m("s", m("b", 2), "n", 1), []Part{{"x.n", 1}, {"x.s.b", 2}}, nil},
		"no members":      {"FB", m(), nil, nil},
		"one of a union":  {"FB", m("u", m("w", 2)), []Part{{"x.u.w", 2}}, nil},
		"blocks":          {"Blocks", []any{m("n", 1), m("s", m("a", 2, "b", 3))}, []Part{{"x[-1].n", 1}, {"x[0].s.a", 2}, {"x[0].s.b", 3}}, nil},
		"two dimensions":  {"Grid", []any{[]any{m("a", 1), m()}, []any{m(), m("b", 2)}}, []Part{{"x[0,5].a", 1}, {"x[1,6].b", 2}}, nil},
		"plain array":     {"ARRAY", []any{1, 2}, []Part{{"x", []any{1, 2}}}, nil},
		"both of a union": {"U", m("i", 1, "w", 1), nil, ErrValue},
		"no such member":  {"S", m("a", 1, "c", 1), nil, ErrValue},
		"no structure":    {"INT", m("a", 1), nil, ErrValue},
		"an array":        {"Blocks", m("n", 1), nil, ErrValue},
		"no array":        {"FB", []any{m()}, nil, ErrValue},
		"too few":         {"Blocks", []any{m("n", 1)}, nil, ErrValue},
		"a short row":     {"Grid", []any{[]any{m()}, []any{m()}}, nil, ErrValue},
		"no row":          {"Grid", []any{m(), 1}, nil, ErrValue},
		"wrong inside":    {"Blocks", []any{m("x", 1), m()}, nil, ErrValue},
		"wrong below":     {"FB", m("s", m("x", 1)), nil, ErrValue},
		"unknown base":    {"Heir", m("a", 1), nil, ErrUnsupportedType},
		"same names":      {"Twice", m("a", 1), nil, ErrMalformed},
	} {
		if got, err := types.Parts(Symbol{Name: "x", Type: c.typ}, c.v); !errors.Is(err, c.err) || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
	small, err := NewTypes(types.List(), TypeLimits{Values: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := small.Parts(Symbol{Name: "x", Type: "FB"}, m("s", m("a", 1))); !errors.Is(err, ErrTypeLimit) {
		t.Error(err)
	}
}

// Elementary types that stand for each other in a circle end every search.
func TestTypesInCircle(t *testing.T) {
	types := table(t, DataType{Name: "BYTE", Type: "USINT", DataType: 17, Size: 1}, DataType{Name: "USINT", Type: "BYTE", DataType: 17, Size: 1})
	if types.IsVariant("BYTE") || types.pointer("USINT") {
		t.Error("a VARIANT or a pointer")
	}
	if v, err := types.Decode("BYTE", []byte{7}); err != nil || v != uint64(7) {
		t.Error(v, err)
	}
}

// Its bytes are an address, however a table describes them.
func TestVariantInValue(t *testing.T) {
	variant := DataType{Name: "VariantType", DataType: 21, Size: 8}
	types := table(t, variant, structure("S", 8, item("v", "VARIANTTYPE", 21, 0, 8)))
	for _, typ := range []string{"S", VariantType} {
		if v, err := types.Decode(typ, make([]byte, 8)); !errors.Is(err, ErrUnsupportedType) || v != nil {
			t.Errorf("%s: %v, %v", typ, v, err)
		}
		if b, err := types.Encode(typ, map[string]any{"v": 1}); !errors.Is(err, ErrUnsupportedType) || b != nil {
			t.Errorf("%s: %x, %v", typ, b, err)
		}
	}
	if _, err := Bind[uint64](types, Symbol{Name: "x", Type: VariantType, Size: 8, DataType: 21}); !errors.Is(err, ErrUnsupportedType) {
		t.Error(err)
	}
	if _, err := Bind[struct{ V uint64 }](types, Symbol{Name: "x", Type: "S", Size: 8, DataType: 65}); !errors.Is(err, ErrUnsupportedType) {
		t.Error(err)
	}
	if _, err := types.Method("S", "M"); err == nil {
		t.Error("a method")
	}
}

func TestPartsOfMaps(t *testing.T) {
	list := DataType{Name: "ARRAY [1..2] OF P", Type: "P", DataType: 65, Size: 8, Dimensions: []Dimension{{1, 2}}}
	types := table(t, structure("P", 4, item("a", "INT", 2, 0, 2), item("b", "INT", 2, 2, 2)), list)
	s := Symbol{Name: "l", Type: list.Name, Size: 8, DataType: 65}
	parts, err := types.Parts(s, []map[string]any{{"a": 1}, {"b": 2}})
	if want := []Part{{"l[1].a", 1}, {"l[2].b", 2}}; err != nil || !reflect.DeepEqual(parts, want) {
		t.Error(parts, err)
	}
	if parts, err := types.Parts(s, []map[string]any{}); err != nil || len(parts) != 1 {
		t.Error(parts, err)
	}
	var none *Types
	if parts, err := none.Parts(Symbol{Name: "n", Type: "INT"}, 5); err != nil || !reflect.DeepEqual(parts, []Part{{"n", 5}}) {
		t.Error(parts, err)
	}
	if _, err := none.Parts(Symbol{Name: "n", Type: "S"}, map[string]any{"a": 1}); !errors.Is(err, ErrValue) {
		t.Error(err)
	}
}

// An element of an array has what the entry of the array says about addresses.
func TestDeclarationExtended(t *testing.T) {
	for _, flags := range []uint32{SymbolExtendedPointer, ExtendedFlagsUnknown} {
		s, err := table(t, DataType{Name: "T_L", Type: "UDINT", DataType: 19, Size: 8, Dimensions: []Dimension{{0, 2}}}).Declaration(Symbol{Type: "UDINT", Size: 4, DataType: 19}, "M.a[0]", func(name string) (Symbol, bool, error) {
			return Symbol{Name: name, Type: "T_L", Size: 8, DataType: 19, ExtendedFlags: flags}, name == "M.a", nil
		})
		if err != nil || s.ExtendedFlags != flags {
			t.Errorf("%#x: %+v, %v", flags, s, err)
		}
	}
}
