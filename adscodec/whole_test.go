// SPDX-License-Identifier: MIT

package adscodec

import (
	"errors"
	"math"
	"testing"
)

// Every type that can be encoded can be copied, and those with an address or something that
// nobody explains cannot.
func TestCheckBytes(t *testing.T) {
	m := func(name, typ string, id, offset, size, flags uint32) DataType {
		return DataType{Name: name, Type: typ, DataType: id, Offset: offset, Size: size, Flags: flags}
	}
	st := func(name string, size uint32, members ...DataType) DataType {
		return DataType{Name: name, DataType: 65, Size: size, Members: members}
	}
	flagged := st("T_Methods", 2, m("a", "INT", 2, 0, 2, 0))
	flagged.Flags = TypeFlagMethods
	types, err := NewTypes([]DataType{
		st("T_Good", 16, m("a", "INT", 2, 0, 2, 0), m("on", "BIT", 33, 16, 1, TypeFlagBitValues), m("b", "DINT", 3, 4, 4, 0), m("c", "T_Text", 30, 8, 6, 0)),
		{Name: "T_Text", Type: "STRING(5)", DataType: 30, Size: 6},
		{Name: "ARRAY [0..1] OF T_Good", Type: "T_Good", DataType: 65, Size: 32, Dimensions: []Dimension{{Length: 2}}},
		st("T_Twice", 12, m("a", "T_Text", 30, 0, 6, 0), m("b", "T_Text", 30, 6, 6, 0)),
		{Name: "T_Heir", Type: "T_Base", DataType: 65, Size: 4, Members: []DataType{m("a", "DINT", 3, 0, 4, 0)}},
		st("T_Union", 4, m("a", "DINT", 3, 0, 4, 0), m("b", "WORD", 18, 0, 2, 0)),
		{Name: "T_Number", DataType: 19, Size: 4},
		st("T_Hidden", 12, m("a", "DINT", 3, 8, 4, 0)),
		st("T_Pointer", 8, m("p", "POINTER TO INT", 65, 0, 8, 0)),
		st("T_Flagged", 8, m("p", "LWORD", 21, 0, 8, 1<<23)),
		{Name: "T_Reference", Type: "LWORD", DataType: 21, Size: 8, Flags: 1 << 2},
		{Name: "ARRAY [0..1] OF T_Reference", Type: "T_Reference", DataType: 65, Size: 16, Dimensions: []Dimension{{Length: 2}}},
		st("T_Opaque", 4, m("x", "T_Nobody", 65, 0, 4, 0)),
		{Name: "T_Blob", DataType: 65, Size: 5},
		flagged,
	}, TypeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	symbol := func(typ string, flags uint32) Symbol {
		s := Symbol{Name: "x", Type: typ, Flags: flags, DataType: 65, Size: 4}
		if typ == "INT (0..5)" {
			s.DataType, s.Size = 2, 2
		}
		return s
	}
	for _, name := range []string{"INT", "STRING(5)", "T_Good", "T_Text", "T_Twice", "ARRAY [0..1] OF T_Good", "T_Union", "T_Number", "INT (0..5)"} {
		if err := types.CheckBytes(symbol(name, SymbolFlagPersistent)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, name := range []string{"T_Hidden", "T_Pointer", "T_Flagged", "T_Reference", "ARRAY [0..1] OF T_Reference", "T_Opaque", "T_Blob", "T_Heir", "T_Methods", "T_Nobody", "POINTER TO INT", "PVOID"} {
		if err := types.CheckBytes(symbol(name, 0)); !errors.Is(err, ErrUnsupportedType) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := types.CheckBytes(symbol("INT", SymbolFlagReference)); !errors.Is(err, ErrUnsupportedType) {
		t.Error(err)
	}
	if err := (*Types)(nil).CheckBytes(symbol("INT", 0)); err != nil {
		t.Error(err)
	}
}

// A structure of 2 GiB and more arrives below zero where an int has 32 bits. It is refused
// for that, and its members are not compared with a size below zero. CheckBytes gives the
// same answer on every platform for a size that fits.
func TestCoveredSize(t *testing.T) {
	member := DataType{Name: "a", Type: "DINT", DataType: 3, Size: 4}
	for _, size := range []uint32{4, 1 << 31, math.MaxUint32} {
		types, err := NewTypes([]DataType{{Name: "Wide", DataType: 65, Size: size, Members: []DataType{member}}}, TypeLimits{})
		if err != nil {
			t.Fatal(err)
		}
		c, index := types.conversion(), types.resolve("Wide").entry
		for _, n := range []int{-1, math.MinInt32, math.MinInt} {
			if err := c.covered(index, n); !errors.Is(err, ErrMalformed) {
				t.Errorf("%d bytes: %v", n, err)
			}
		}
		err = types.CheckBytes(Symbol{Name: "wide", Type: "Wide", Size: size})
		if size == 4 && err != nil || size != 4 && err == nil {
			t.Errorf("a structure of %d bytes with a member of 4: %v", size, err)
		}
	}
}
