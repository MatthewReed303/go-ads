// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

type (
	state  int16
	inner  struct{ Small, Large any }
	common struct{ ID uint32 }
	badTag struct {
		Small int16 `ads:"small,y"`
	}
)

// mapped has a member of every kind.
func mapped(t testing.TB) *Types {
	return table(t,
		DataType{Name: "E", Type: "INT", DataType: 2, Size: 2, Enum: []EnumValue{{Name: "Off", Value: int64(0)}, {Name: "On", Value: int64(1)}}},
		DataType{Name: "Level", Type: "INT (1..5)", DataType: 2, Size: 2},
		DataType{Name: "INT (1..5)", Type: "INT", DataType: 2, Size: 2},
		DataType{Name: "Inner", DataType: 65, Size: 16, Members: []DataType{{Name: "small", Type: "BYTE", DataType: 17, Size: 1}, {Name: "large", Type: "LINT", DataType: 20, Size: 8, Offset: 8}}},
		DataType{Name: "Grid", Type: "INT", DataType: 2, Size: 12, Dimensions: []Dimension{{0, 2}, {-1, 3}}},
		DataType{Name: "S", DataType: 65, Size: 112, Members: []DataType{
			{Name: "nSpeed", Type: "REAL", DataType: 4, Size: 4},
			{Name: "on", Type: "BOOL", DataType: 33, Size: 1, Offset: 4},
			{Name: "b0", Type: "BIT", DataType: 33, Size: 1, Offset: 40, Flags: TypeFlagBitValues},
			{Name: "b1", Type: "BIT", DataType: 33, Size: 1, Offset: 41, Flags: TypeFlagBitValues},
			{Name: "state", Type: "E", DataType: 2, Size: 2, Offset: 6},
			{Name: "inners", Type: "Inner", DataType: 65, Size: 32, Offset: 8, Dimensions: []Dimension{{1, 2}}},
			{Name: "grid", Type: "Grid", DataType: 2, Size: 12, Offset: 40},
			{Name: "raw", Type: "BYTE", DataType: 17, Size: 4, Offset: 52, Dimensions: []Dimension{{0, 4}}},
			{Name: "text", Type: "STRING(7)", DataType: 30, Size: 8, Offset: 56},
			{Name: "wide", Type: "WSTRING(3)", DataType: 31, Size: 8, Offset: 64},
			{Name: "wait", Type: "TIME", DataType: 19, Size: 4, Offset: 72},
			{Name: "at", Type: "DT", DataType: 19, Size: 4, Offset: 76},
			{Name: "level", Type: "Level", DataType: 2, Size: 2, Offset: 80},
			{Name: "count", Type: "UINT", DataType: 18, Size: 2, Offset: 82},
			{Name: "id", Type: "UDINT", DataType: 19, Size: 4, Offset: 84},
			{Name: "exact", Type: "LREAL", DataType: 5, Size: 8, Offset: 88},
			{Name: "all", Type: "LWORD", DataType: 21, Size: 8, Offset: 96},
			{Name: "least", Type: "SINT", DataType: 16, Size: 1, Offset: 104},
			{Name: "ticks", Type: "TIME", DataType: 19, Size: 4, Offset: 108},
		}},
	)
}

type whole struct {
	common          // id
	Speed   float64 `ads:"NSPEED"`
	On      bool
	B0      bool
	Flag    any `ads:"b1"`
	State   state
	Inners  [2]inner
	Grid    [][3]int16
	Raw     []byte
	Text    string
	Wide    string
	Wait    time.Duration
	At      time.Time
	Level   int
	Count   int32
	Exact   float64
	All     uint64
	Least   int8
	Ticks   uint32
	Note    string `ads:"-"`
	private int
}

func wholeValue() whole {
	return whole{
		common: common{math.MaxUint32}, Speed: 1.5, On: true, Flag: true, State: -3,
		Inners: [2]inner{{uint64(1), int64(-1)}, {uint64(2), int64(math.MinInt64)}},
		Grid:   [][3]int16{{1, 2, 3}, {4, 5, -6}}, Raw: []byte{9, 8, 7, 6}, Text: "caf\u00e9", Wide: "\u20ac!", Wait: 1500 * time.Millisecond,
		At: time.Date(2026, 12, 27, 1, 2, 3, 0, time.UTC), Level: 5, Count: 65535, Exact: math.Pi, All: math.MaxUint64, Least: -128, Ticks: 7,
	}
}

func sym(typ string, size uint32) Symbol { return Symbol{Name: "x", Type: typ, Size: size} }

// The struct has the values that the table alone gives, in both directions.
func TestBind(t *testing.T) {
	types := mapped(t)
	b, err := Bind[whole](types, sym("S", 112))
	if err != nil {
		t.Fatal(err)
	}
	want := wholeValue()
	data, err := b.Encode(want)
	if err != nil || b.Writable() != nil {
		t.Fatal(err, b.Writable())
	}
	v, err := types.Decode("S", data)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := types.Encode("S", v); err != nil || !bytes.Equal(again, data) {
		t.Errorf("%x, %v, want %x", again, err, data)
	}
	m := v.(map[string]any)
	for name, want := range map[string]any{"nSpeed": 1.5, "on": true, "b0": false, "b1": true, "state": int64(-3), "text": "caf\u00e9", "wide": "\u20ac!", "wait": want.Wait, "at": want.At, "level": int64(5), "count": uint64(65535), "all": uint64(math.MaxUint64), "least": int64(-128),
		"grid": []any{[]any{int64(1), int64(2), int64(3)}, []any{int64(4), int64(5), int64(-6)}}, "raw": []any{uint64(9), uint64(8), uint64(7), uint64(6)}} {
		if !reflect.DeepEqual(m[name], want) {
			t.Errorf("%s: %v, want %v", name, m[name], want)
		}
	}
	got, err := b.Decode(data)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v", got, err)
	}
	// Again into the same memory, and nothing of the last value stays.
	grid, raw := &got.Grid[0], &got.Raw[0]
	got.Grid, got.Raw, got.Note, got.private = got.Grid[:1], got.Raw[:2], "kept", 7
	want.Note, want.Text, want.private = "kept", "x", 7 // what has no member stays as it was
	copy(data[56:], "x\x00\x00\x00\x00")
	if err := b.DecodeInto(data, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, %v", got, err)
	}
	if &got.Grid[0] != grid || &got.Raw[0] != raw {
		t.Error("other memory")
	}
	if _, err := b.Decode(data[1:]); !errors.Is(err, ErrMalformed) {
		t.Error(err)
	}
}

// Any gives what the table gives.
func TestBindAny(t *testing.T) {
	types := mapped(t)
	b, err := Bind[any](types, sym("Inner", 16))
	if err != nil || b.Writable() != nil {
		t.Fatal(err)
	}
	want := map[string]any{"small": uint64(3), "large": int64(-4)}
	data, err := b.Encode(want)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := b.Decode(data); err != nil || !reflect.DeepEqual(v, want) {
		t.Error(v, err)
	}
	if _, err := b.Decode(nil); err == nil {
		t.Error("no bytes")
	}
	if _, err := b.Encode(nil); !errors.Is(err, ErrValue) {
		t.Error(err)
	}
	// In a struct, for an array with two dimensions, and for one of them.
	var part struct {
		_    struct{} `ads:",partial"`
		Grid any
	}
	p, err := Bind[struct {
		_    struct{} `ads:",partial"`
		Grid any
	}](types, sym("S", 112))
	if err != nil {
		t.Fatal(err)
	}
	if part, err = p.Decode(make([]byte, 112)); err != nil || !reflect.DeepEqual(part.Grid, []any{[]any{int64(0), int64(0), int64(0)}, []any{int64(0), int64(0), int64(0)}}) {
		t.Error(part, err)
	}
	if _, err := p.Encode(part); !errors.Is(err, ErrMapping) || !errors.Is(p.Writable(), ErrMapping) {
		t.Error(err)
	}
	rows, err := Bind[[]any](types, sym("Grid", 12))
	if err != nil {
		t.Fatal(err)
	}
	if v, err := rows.Decode([]byte{1, 0, 2, 0, 3, 0, 4, 0, 5, 0, 6, 0}); err != nil || !reflect.DeepEqual(v, []any{[]any{int64(1), int64(2), int64(3)}, []any{int64(4), int64(5), int64(6)}}) {
		t.Error(v, err)
	} else if out, err := rows.Encode(v); err != nil || out[10] != 6 {
		t.Errorf("%x, %v", out, err)
	}
	for _, bad := range [][]any{{1, 2}, {[]any{1, 2, 3}, []any{1, 2, "x"}}, {nil, nil}} {
		if _, err := rows.Encode(bad); !errors.Is(err, ErrValue) {
			t.Errorf("%v: %v", bad, err)
		}
	}
}

func fit[T any](types *Types, typ string, size uint32) error {
	_, err := Bind[T](types, sym(typ, size))
	return err
}

// A Go type fits when it holds every value.
func TestBindFits(t *testing.T) {
	types := mapped(t)
	for name, c := range map[string]struct {
		err  error
		want error
	}{
		"BOOL bool":            {fit[bool](nil, "BOOL", 1), nil},
		"BOOL int":             {fit[int8](nil, "BOOL", 1), ErrMapping},
		"SINT int8":            {fit[int8](nil, "SINT", 1), nil},
		"SINT uint8":           {fit[uint8](nil, "SINT", 1), ErrMapping},
		"SINT uint64":          {fit[uint64](nil, "SINT", 1), ErrMapping},
		"USINT int8":           {fit[int8](nil, "USINT", 1), ErrMapping},
		"USINT int16":          {fit[int16](nil, "USINT", 1), nil},
		"UINT uint16":          {fit[uint16](nil, "UINT", 2), nil},
		"UINT int":             {fit[int](nil, "UINT", 2), nil},
		"UINT int16":           {fit[int16](nil, "UINT", 2), ErrMapping},
		"DINT int":             {fit[int](nil, "DINT", 4), nil},
		"UDINT int":            {fit[int](nil, "UDINT", 4), ErrMapping},
		"UDINT uint":           {fit[uint](nil, "UDINT", 4), nil},
		"LINT int":             {fit[int](nil, "LINT", 8), ErrMapping},
		"LINT int64":           {fit[int64](nil, "LINT", 8), nil},
		"LINT Duration":        {fit[time.Duration](nil, "LINT", 8), ErrMapping},
		"ULINT int64":          {fit[int64](nil, "ULINT", 8), ErrMapping},
		"ULINT uintptr":        {fit[uintptr](nil, "ULINT", 8), ErrMapping},
		"DINT float64":         {fit[float64](nil, "DINT", 4), ErrMapping},
		"REAL float32":         {fit[float32](nil, "REAL", 4), nil},
		"REAL float64":         {fit[float64](nil, "REAL", 4), nil},
		"LREAL float32":        {fit[float32](nil, "LREAL", 8), ErrMapping},
		"STRING string":        {fit[string](nil, "STRING(5)", 6), nil},
		"STRING bytes":         {fit[[]byte](nil, "STRING(5)", 6), ErrMapping},
		"TIME Duration":        {fit[time.Duration](nil, "TIME", 4), nil},
		"TIME uint32":          {fit[uint32](nil, "TIME", 4), nil},
		"TIME int32":           {fit[int32](nil, "TIME", 4), ErrMapping},
		"TIME Time":            {fit[time.Time](nil, "TIME", 4), ErrMapping},
		"LTIME int64":          {fit[int64](nil, "LTIME", 8), ErrMapping},
		"DATE Time":            {fit[time.Time](nil, "DATE", 4), nil},
		"DATE Duration":        {fit[time.Duration](nil, "DATE", 4), ErrMapping},
		"enumeration":          {fit[state](types, "E", 2), nil},
		"enumeration string":   {fit[string](types, "E", 2), ErrMapping},
		"subrange":             {fit[int16](types, "Level", 2), nil},
		"subrange int8":        {fit[int8](types, "Level", 2), ErrMapping},
		"array":                {fit[[2][3]int16](types, "Grid", 12), nil},
		"array, other length":  {fit[[2][4]int16](types, "Grid", 12), ErrMapping},
		"array, one dimension": {fit[[]int16](types, "Grid", 12), ErrMapping},
		"array int":            {fit[int](types, "Grid", 12), ErrMapping},
		"structure":            {fit[inner](types, "Inner", 16), nil},
		"structure int":        {fit[int](types, "Inner", 16), ErrMapping},
		"structure Time":       {fit[time.Time](types, "Inner", 16), ErrMapping},
		"structure map":        {fit[map[string]any](types, "Inner", 16), ErrMapping},
		"structure pointer":    {fit[*inner](types, "Inner", 16), ErrMapping},
		"no such type":         {fit[int](types, "Nothing", 2), ErrUnsupportedType},
		"other size":           {fit[int16](nil, "INT", 4), ErrUnsupportedType},
	} {
		if !errors.Is(c.err, c.want) {
			t.Errorf("%s: %v", name, c.err)
		}
	}
	if err := fit[int](nil, "LINT", 8); !strings.Contains(err.Error(), "32 bits") {
		t.Error(err)
	}
}

func TestBindNames(t *testing.T) {
	types := table(t,
		DataType{Name: "Inner", DataType: 65, Size: 4, Members: []DataType{{Name: "small", Type: "INT", DataType: 2, Size: 2}, {Name: "large", Type: "INT", DataType: 2, Size: 2, Offset: 2}}},
		DataType{Name: "Twice", DataType: 65, Size: 4, Members: []DataType{{Name: "a", Type: "INT", DataType: 2, Size: 2}, {Name: "A", Type: "INT", DataType: 2, Size: 2, Offset: 2}}},
		DataType{Name: "Lost", DataType: 65, Size: 2, Members: []DataType{{Name: "a\ufffd", Type: "INT", DataType: 2, Size: 2}}},
	)
	type common struct{ Small int16 }
	for name, c := range map[string]struct {
		err  error
		text string // of the error; none for nil
	}{
		"no field for a member":  {fit[struct{ Small int16 }](types, "Inner", 4), "Inner.large"},
		"no member for a field":  {fit[struct{ Small, Large, Other int16 }](types, "Inner", 4), "Inner.Other"},
		"both, and a wrong type": {fit[struct{ Small, Larg float32 }](types, "Inner", 4), "Inner.small: adscodec: the Go type does not fit: float32 for INT of 2 bytes; Inner.large"},
		"partial": {fit[struct {
			_     struct{} `ads:",partial"`
			Large int16
		}](types, "Inner", 4), ""},
		"embedded": {fit[struct {
			common
			Large int16
		}](types, "Inner", 4), ""},
		"embedded, twice": {fit[struct {
			common
			SMALL, Large int16
		}](types, "Inner", 4), "two fields for SMALL"},
		"embedded, wrong": {fit[struct {
			badTag
			Large int16
		}](types, "Inner", 4), "unknown option"},
		"option": {fit[struct {
			Small int16 `ads:"small,omitempty"`
		}](types, "Inner", 4), "unknown option"},
		"not exported": {fit[struct {
			small int16 `ads:"small"`
		}](types, "Inner", 4), "not exported"},
		"members that differ in case": {fit[struct{ A int16 }](types, "Twice", 4), "another member"},
		"a member that was not decoded": {fit[struct {
			A int16 `ads:"a\ufffd"`
		}](types, "Lost", 2), "no field"},
	} {
		if c.text == "" && c.err != nil || c.text != "" && (!errors.Is(c.err, ErrMapping) || !strings.Contains(c.err.Error(), c.text)) {
			t.Errorf("%s: %v", name, c.err)
		}
	}
}

// What the type cannot hold is an error in both directions, and names the place.
func TestBindValues(t *testing.T) {
	types := mapped(t)
	b, err := Bind[whole](types, sym("S", 112))
	if err != nil {
		t.Fatal(err)
	}
	for text, change := range map[string]func(v *whole){
		"nSpeed: ":                       func(v *whole) { v.Speed = math.MaxFloat64 },
		"b1: ":                           func(v *whole) { v.Flag = 1 },
		"inners: [2]: ":                  func(v *whole) { v.Inners[1].Small = 256 },
		"grid: ":                         func(v *whole) { v.Grid = v.Grid[:1] },
		"raw: ":                          func(v *whole) { v.Raw = nil },
		"text: ":                         func(v *whole) { v.Text = "\u20ac" },
		"text: adscodec: value does not": func(v *whole) { v.Text = "12345678" },
		"wide: ":                         func(v *whole) { v.Wide = "1234" },
		"wait: ":                         func(v *whole) { v.Wait = time.Microsecond },
		"at: ":                           func(v *whole) { v.At = time.Time{} },
		"6 is outside INT (1..5)":        func(v *whole) { v.Level = 6 },
		"level: ":                        func(v *whole) { v.Level = math.MinInt32 },
		"count: ":                        func(v *whole) { v.Count = -1 },
	} {
		v := wholeValue()
		change(&v)
		if _, err := b.Encode(v); !errors.Is(err, ErrValue) || !strings.Contains(err.Error(), text) {
			t.Errorf("%s: %v", text, err)
		}
	}
	for typ, c := range map[string]struct {
		data []byte
		err  error
	}{
		"LTIME": {bytes.Repeat([]byte{255}, 8), fit2[time.Duration]("LTIME", bytes.Repeat([]byte{255}, 8))},
		"LDT":   {bytes.Repeat([]byte{255}, 8), fit2[time.Time]("LDT", bytes.Repeat([]byte{255}, 8))},
		"TOD":   {bytes.Repeat([]byte{255}, 4), fit2[[]time.Duration]("TOD", bytes.Repeat([]byte{255}, 4))},
	} {
		if typ != "TOD" && !errors.Is(c.err, ErrValue) || typ == "TOD" && !errors.Is(c.err, ErrMapping) {
			t.Errorf("%s: %v", typ, c.err)
		}
	}
	unknown, err := Bind[[2]string]((*Types)(nil).WithUnknownStrings(), sym("ARRAY [0..1] OF STRING(1)", 4))
	if err == nil {
		_, err = unknown.Decode([]byte{'a', 0, 0xe9, 0})
	}
	if !errors.Is(err, ErrUnsupportedType) {
		t.Error(err)
	}
	named, err := Bind[string]((*Types)(nil).WithUnknownStrings(), sym("STRING(1)", 2))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := named.Decode([]byte{0xe9, 0}); !errors.Is(err, ErrUnsupportedType) {
		t.Error(err)
	}
	if v, err := named.Decode([]byte{'a', 0}); err != nil || v != "a" {
		t.Error(v, err)
	}
}

func fit2[T any](typ string, data []byte) error {
	b, err := Bind[T](nil, sym(typ, uint32(len(data))))
	if err != nil {
		return err
	}
	_, err = b.Decode(data)
	return err
}

// An address and a function block can be read, and not written.
func TestBindReadOnly(t *testing.T) {
	types := table(t,
		DataType{Name: "Union", DataType: 65, Size: 4, Members: []DataType{{Name: "n", Type: "DINT", DataType: 3, Size: 4}, {Name: "f", Type: "REAL", DataType: 4, Size: 4}}},
		DataType{Name: "Block", DataType: 65, Size: 12, Members: []DataType{{Name: "n", Type: "DINT", DataType: 3, Size: 4, Offset: 8}}},
		DataType{Name: "Ptr", DataType: 65, Size: 8, Members: []DataType{{Name: "p", Type: "POINTER TO INT", DataType: 65, Size: 8}}},
		DataType{Name: "Odd", Type: "INT (A..B)", DataType: 2, Size: 2},
		DataType{Name: "INT (A..B)", Type: "INT", DataType: 2, Size: 2},
		DataType{Name: "Property", DataType: 65, Size: 2, Members: []DataType{{Name: "n", Type: "INT", DataType: 2, Size: 2}, {Name: "p", Type: "INT", DataType: 2, Size: 2, Flags: 1 << 5, Offset: math.MaxUint32}}},
	)
	flagged := sym("DINT", 4)
	flagged.Flags = SymbolFlagReference
	union, err := Bind[struct {
		N int32
		F float32
	}](types, sym("Union", 4))
	if err != nil {
		t.Fatal(err)
	}
	if v, err := union.Decode([]byte{0, 0, 0x80, 0x3f}); err != nil || v.F != 1 || v.N != 0x3f800000 {
		t.Error(v, err)
	} else if b, err := union.Encode(v); err != nil || !bytes.Equal(b, []byte{0, 0, 0x80, 0x3f}) { // as it was
		t.Errorf("%x, %v", b, err)
	} else if v.N++; true {
		if b, err := union.Encode(v); !errors.Is(err, ErrValue) {
			t.Errorf("%x, %v", b, err)
		}
	}
	block, errBlock := Bind[struct{ N int32 }](types, sym("Block", 12))
	pointer, errPointer := Bind[struct{ P uint64 }](types, sym("Ptr", 8))
	reference, errReference := Bind[int32](types, flagged)
	odd, errOdd := Bind[int16](types, sym("Odd", 2))
	if err := errors.Join(errBlock, errPointer, errReference, errOdd); err != nil {
		t.Fatal(err)
	}
	if v, err := pointer.Decode([]byte{1, 0, 0, 0, 0, 0, 0, 0}); err != nil || v.P != 1 {
		t.Error(v, err)
	}
	_, errPointer = pointer.Encode(struct{ P uint64 }{1})
	for name, err := range map[string]error{"block": block.Writable(), "pointer": errPointer, "reference": reference.Writable(), "bounds": odd.Writable()} {
		if !errors.Is(err, ErrUnsupportedType) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := fit[struct{ N int16 }](types, "Property", 2); err != nil {
		t.Error(err)
	}
	if err := fit[struct{ N, P int16 }](types, "Property", 2); !errors.Is(err, ErrUnsupportedType) {
		t.Error(err)
	}
}

// A table with entries that contradict each other gives errors and no panic.
func TestBindMalformed(t *testing.T) {
	types := table(t,
		DataType{Name: "After", DataType: 65, Size: 2, Members: []DataType{{Name: "n", Type: "DINT", DataType: 3, Size: 4}}},
		DataType{Name: "Bit", DataType: 65, Size: 1, Members: []DataType{{Name: "n", Type: "BIT", DataType: 33, Size: 1, Offset: 9, Flags: TypeFlagBitValues}}},
		DataType{Name: "Short", DataType: 65, Size: 4, Members: []DataType{{Name: "n", Type: "DINT", DataType: 3, Size: 2}}},
		DataType{Name: "Ragged", Type: "INT", DataType: 2, Size: 5, Dimensions: []Dimension{{0, 2}}},
		DataType{Name: "Opaque", DataType: 65, Size: 3},
		DataType{Name: "Alias", Type: "Ragged", DataType: 2, Size: 4},
		DataType{Name: "Heir", DataType: 65, Size: 4, Type: "Missing", Flags: 0, Members: []DataType{{Name: "n", Type: "Opaque", DataType: 65, Size: 3}}},
		DataType{Name: "Foreign", DataType: 65, Size: 2, Members: []DataType{{Name: "n", Type: "E_Library", DataType: 2, Size: 2}}},
		DataType{Name: "Times", Type: "LTIME", DataType: 21, Size: 16, Dimensions: []Dimension{{1, 2}}},
		DataType{Name: "Empty", Type: "INT", DataType: 2, Dimensions: []Dimension{{0, 0}}},
		DataType{Name: "Bits", DataType: 65, Size: 1, Members: []DataType{{Name: "n", Type: "BIT", DataType: 33, Size: 1, Flags: TypeFlagBitValues}}},
	)
	type n struct{ N int32 }
	for name, err := range map[string]error{
		"after the end": fit[n](types, "After", 2), "bit after the end": fit[struct{ N bool }](types, "Bit", 1), "short": fit[n](types, "Short", 4), "ragged": fit[[]int16](types, "Ragged", 5), "alias": fit[[]int16](types, "Alias", 4),
	} {
		if !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, err := range map[string]error{"opaque": fit[int32](types, "Opaque", 3), "member": fit[n](types, "Heir", 4)} {
		if !errors.Is(err, ErrUnsupportedType) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := fit[struct{ N int }](types, "Bits", 1); !errors.Is(err, ErrMapping) {
		t.Error(err)
	}
	// A type of a library that the table does not have: its number says what it is.
	foreign, err := Bind[struct{ N int16 }](types, sym("Foreign", 2))
	if err != nil {
		t.Fatal(err)
	}
	if v, err := foreign.Decode([]byte{0xfe, 0xff}); err != nil || v.N != -2 {
		t.Error(v, err)
	}
	times, err := Bind[[2]time.Duration](types, sym("Times", 16))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := times.Decode(append(make([]byte, 8), bytes.Repeat([]byte{0xff}, 8)...)); !errors.Is(err, ErrValue) || !strings.Contains(err.Error(), "[2]") {
		t.Error(err)
	}
	var many struct{ A, B, C, D, E, F, G, H, I, J, K, L int }
	if err := bindError(types, sym("Foreign", 2), many); !errors.Is(err, ErrMapping) || !strings.Contains(err.Error(), "3 more") {
		t.Error(err)
	}
	empty, err := Bind[[]int16](types, sym("Empty", 0))
	if err != nil {
		t.Fatal(err)
	}
	if v, err := empty.Decode(nil); err != nil || v == nil || len(v) != 0 {
		t.Error(v, err)
	}
	if b, err := empty.Encode(nil); err != nil || len(b) != 0 {
		t.Error(b, err)
	}
}

func bindError[T any](types *Types, s Symbol, _ T) error {
	_, err := Bind[T](types, s)
	return err
}

func TestBindLimits(t *testing.T) {
	list := []DataType{
		{Name: "Row", Type: "INT", DataType: 2, Size: 20, Dimensions: []Dimension{{0, 10}}},
		{Name: "Rows", Type: "Row", DataType: 2, Size: 200, Dimensions: []Dimension{{0, 10}}},
		{Name: "Two", DataType: 65, Size: 40, Members: []DataType{{Name: "a", Type: "Row", DataType: 2, Size: 20}, {Name: "b", Type: "Row", DataType: 2, Size: 20, Offset: 20}}},
		{Name: "Inline", DataType: 65, Size: 40, Members: []DataType{{Name: "a", Type: "INT", DataType: 2, Size: 20, Dimensions: []Dimension{{0, 10}}}, {Name: "b", Type: "INT", DataType: 2, Size: 20, Offset: 20, Dimensions: []Dimension{{0, 10}}}}},
	}
	limited := func(l TypeLimits) *Types {
		types, err := NewTypes(list, l)
		if err != nil {
			t.Fatal(err)
		}
		return types
	}
	type two struct{ A, B []int16 }
	for name, err := range map[string]error{
		"parts of an array":     fit[[][]int16](limited(TypeLimits{Values: 100}), "Rows", 200),
		"parts of a structure":  fit[two](limited(TypeLimits{Values: 15}), "Two", 40),
		"types":                 fit[two](limited(TypeLimits{Values: 2}), "Two", 40),
		"types, two dimensions": fit[[2][3]int16](limitedGrid(t), "Grid", 12),
		"bytes":                 fit[two](limited(TypeLimits{Bytes: 39}), "Two", 40),
	} {
		if !errors.Is(err, ErrTypeLimit) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The parts of what is any are counted for the whole value.
	b, err := Bind[struct{ A, B any }](limited(TypeLimits{Values: 15}), sym("Two", 40))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Decode(make([]byte, 40)); !errors.Is(err, ErrTypeLimit) {
		t.Error(err)
	}
	refused, row := 0, make([]any, 10)
	for i := range row {
		row[i] = i
	}
	for n := 3; ; n++ {
		b, err := Bind[struct{ A, B any }](limited(TypeLimits{Values: n}), sym("Inline", 40))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Encode(struct{ A, B any }{row, row}); err == nil {
			break
		} else if refused++; !errors.Is(err, ErrTypeLimit) {
			t.Fatal(n, err)
		}
	}
	if refused < 15 {
		t.Errorf("%d limits were too low for 23 parts", refused)
	}
}

func limitedGrid(t *testing.T) *Types {
	types, err := NewTypes([]DataType{{Name: "Grid", Type: "INT", DataType: 2, Size: 12, Dimensions: []Dimension{{0, 2}, {0, 3}}}}, TypeLimits{Values: 1})
	if err != nil {
		t.Fatal(err)
	}
	return types
}

// Whatever the bytes are, the struct and the table agree, and what was read can be
// written.
func FuzzBind(f *testing.F) {
	f.Add([]byte{1, 2, 3})
	f.Add(bytes.Repeat([]byte{0xff}, 112))
	f.Add(bytes.Repeat([]byte{'a', 0}, 56))
	types := mapped(f)
	b, err := Bind[whole](types, sym("S", 112))
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, seed []byte) {
		data := make([]byte, 112)
		copy(data, seed)
		got, err := b.Decode(data)
		if err != nil {
			t.Fatal(err) // no value of these types is out of the range of the struct
		}
		v, err := types.Decode("S", data)
		if err != nil {
			t.Fatal(err)
		}
		m := v.(map[string]any)
		if got.On != m["on"] || got.Text != m["text"] || got.Wide != m["wide"] || got.Wait != m["wait"] || !got.At.Equal(m["at"].(time.Time)) || int64(got.Least) != m["least"] || uint64(got.ID) != m["id"] || got.All != m["all"] ||
			int64(got.Grid[1][2]) != m["grid"].([]any)[1].([]any)[2] || uint64(got.Raw[3]) != m["raw"].([]any)[3] || got.Inners[1].Large != m["inners"].([]any)[1].(map[string]any)["large"] {
			t.Errorf("%+v\n%v", got, m)
		}
		one, err := b.Encode(got)
		two, errTable := types.Encode("S", v)
		if (err == nil) != (errTable == nil) || !bytes.Equal(one, two) {
			t.Errorf("%x, %v\n%x, %v", one, err, two, errTable)
		}
	})
}

func BenchmarkDecode(b *testing.B) {
	types := mapped(b)
	data := make([]byte, 112)
	copy(data[56:], "text")
	b.Run("map", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := types.Decode("S", data); err != nil {
				b.Fatal(err)
			}
		}
	})
	type plain struct {
		_      struct{} `ads:",partial"`
		Speed  float32  `ads:"nSpeed"`
		On     bool
		State  state
		Grid   [2][3]int16
		Raw    []byte
		Text   string
		Wait   time.Duration
		At     time.Time
		Exact  float64
		Inners [2]struct {
			Small uint8
			Large int64
		}
	}
	bound, err := Bind[plain](types, sym("S", 112))
	if err != nil {
		b.Fatal(err)
	}
	b.Run("struct", func(b *testing.B) {
		b.ReportAllocs()
		var v plain
		for b.Loop() {
			if err := bound.DecodeInto(data, &v); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// Reading the same variable again takes no memory.
func TestDecodeIntoAllocates(t *testing.T) {
	list, data := longArray(t, 1000, 1)
	b, err := Bind[[]uint16](list, sym("A", 1000))
	if err == nil {
		_, err = b.Decode(data)
	}
	if err != nil {
		t.Fatal(err)
	}
	var v []uint16
	if n := testing.AllocsPerRun(100, func() { _ = b.DecodeInto(data, &v) }); n != 0 || len(v) != 1000 {
		t.Errorf("%v allocations, %d elements", n, len(v))
	}
}
