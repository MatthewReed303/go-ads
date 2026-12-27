// SPDX-License-Identifier: MIT

package adscodec

import (
	"errors"
	"testing"
)

// limitTypes has everything that counts: members in the same bytes, arrays in arrays,
// arrays of members, bits, an alias, an enumeration, a member without bytes and a pointer.
func limitTypes(t *testing.T, limits TypeLimits) *Types {
	t.Helper()
	types, err := NewTypes([]DataType{
		{Name: "Union", DataType: 65, Size: 32, Members: []DataType{{Name: "a", Type: "STRING(31)", DataType: 30, Size: 32}, {Name: "b", Type: "STRING(31)", DataType: 30, Size: 32}}},
		{Name: "Unions", Type: "Union", DataType: 65, Size: 64, Dimensions: []Dimension{{0, 2}}},
		{Name: "Grid", Type: "INT", DataType: 2, Size: 12, Dimensions: []Dimension{{0, 2}, {1, 3}}},
		{Name: "Map", Type: "Grid", DataType: 2, Size: 12},
		{Name: "Speed", Type: "INT", DataType: 2, Size: 2},
		{Name: "E", Type: "INT", DataType: 2, Size: 2, Enum: []EnumValue{{Name: "on", Value: int64(1)}}},
		{Name: "All", DataType: 65, Size: 100, Members: []DataType{
			{Name: "unions", Type: "Unions", DataType: 65, Size: 64},
			{Name: "again", Type: "Union", DataType: 65, Size: 32, Offset: 16},
			{Name: "grid", Type: "Grid", DataType: 2, Size: 12, Offset: 64},
			{Name: "list", Type: "INT", DataType: 2, Size: 4, Offset: 64, Dimensions: []Dimension{{0, 2}}},
			{Name: "raw", Type: "BYTE", DataType: 17, Size: 4, Offset: 64, Dimensions: []Dimension{{0, 4}}},
			{Name: "speed", Type: "Speed", DataType: 2, Size: 2, Offset: 76}, {Name: "e", Type: "E", DataType: 2, Size: 2, Offset: 78},
			{Name: "bit", Type: "BIT", DataType: 33, Size: 1, Offset: 80 * 8, Flags: TypeFlagBitValues},
			{Name: "p", Type: "POINTER TO INT", DataType: 65, Size: 8, Offset: 88},
			{Name: "static", Type: "INT", DataType: 2, Size: 2, Flags: TypeFlagStatic},
		}}}, limits)
	if err != nil {
		t.Fatal(err)
	}
	return types
}

type limitUnion struct{ A, B string }

type limitAll[U, G, L, R, N, B any] struct {
	Unions []U
	Again  U
	Grid   G
	List   L
	Raw    R
	Speed  N
	E      N
	Bit    B
	P      uint64
}

// A Go type is held to the same limits as a value of Decode, whichever part of it is an any.
func TestBindLimitsAsDecode(t *testing.T) {
	data := make([]byte, 100)
	for name, decode := range map[string]func(types *Types) error{
		"plain":       limited[limitAll[limitUnion, [2][3]int16, [2]int16, []byte, int16, bool]](data),
		"any":         limited[limitAll[any, any, any, any, any, any]](data),
		"any inside":  limited[limitAll[struct{ A, B any }, [][]any, []any, []any, int16, any]](data),
		"any, mixed":  limited[limitAll[limitUnion, []any, any, []byte, any, bool]](data),
		"any, others": limited[limitAll[any, [2][3]int16, []any, any, int16, bool]](data),
	} {
		refused, accepted := 0, 0
		for n := 1; n <= 400; n++ {
			for kind, l := range map[string]TypeLimits{"parts": {Values: n}, "bytes": {Bytes: n}} {
				types := limitTypes(t, l)
				_, want := types.Decode("All", data)
				got := decode(types)
				if (got == nil) != (want == nil) || got != nil && (!errors.Is(got, ErrTypeLimit) || !errors.Is(want, ErrTypeLimit)) {
					t.Fatalf("%s, %d %s: %v, and Decode says %v", name, n, kind, got, want)
				}
				if want == nil {
					accepted++
				} else {
					refused++
				}
			}
		}
		if refused < 100 || accepted < 100 {
			t.Errorf("%d refused, %d accepted", refused, accepted)
		}
	}
}

func limited[T any](data []byte) func(*Types) error {
	return func(types *Types) error {
		b, err := Bind[T](types, Symbol{Name: "x", Type: "All", Size: uint32(len(data))})
		if err != nil {
			return err
		}
		_, err = b.Decode(data)
		return err
	}
}

// Two strings in the same 32 bytes are 64 bytes to decode.
func TestBindOverlappingMembers(t *testing.T) {
	for bytes, want := range map[int]error{32: ErrTypeLimit, 63: ErrTypeLimit, 64: nil} {
		types := limitTypes(t, TypeLimits{Bytes: bytes})
		b, err := Bind[limitUnion](types, Symbol{Name: "u", Type: "Union", Size: 32})
		if err == nil {
			_, err = b.Decode(make([]byte, 32))
		}
		if !errors.Is(err, want) {
			t.Errorf("%d bytes: %v, want %v", bytes, err, want)
		}
	}
}

// What an alias stands for is one part more.
func TestBindLimitOfAlias(t *testing.T) {
	for n := 1; n < 15; n++ {
		types := limitTypes(t, TypeLimits{Values: n})
		_, want := types.Decode("Map", make([]byte, 12))
		_, err := Bind[[2][3]int16](types, Symbol{Name: "m", Type: "Map", Size: 12})
		if errors.Is(err, ErrTypeLimit) != errors.Is(want, ErrTypeLimit) || (err == nil) != (want == nil) || (err == nil) != (n >= 10) {
			t.Errorf("%d parts: %v, and Decode says %v", n, err, want)
		}
	}
}
