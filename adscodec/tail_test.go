// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// The end of the entries, as ads-client reads it. No recording has these flags.
func TestSymbolExtendedFlags(t *testing.T) {
	s := Symbol{Name: "x", Type: "UDINT", Size: 4, DataType: 19, Flags: 3<<8 | SymbolFlagExtended, ExtendedFlags: SymbolExtendedPointer | SymbolExtendedVariant, Attributes: []Attribute{{"a", "b"}}}
	b, err := s.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(b, unhex(t, "0100 01 01 6100 6200 11000000")) {
		t.Errorf("%x", b)
	}
	got, rest, err := ParseSymbol(b)
	s.Flags |= SymbolFlagAttributes
	if err != nil || len(rest) > 0 || !reflect.DeepEqual(got, s) || got.Context() != 3 {
		t.Errorf("%+v, %v", got, err)
	}
	// Zero is a value too, and earlier names are not written.
	for sent, want := range map[uint32]uint32{0: 0, SymbolExtendedRefactorInfo | SymbolExtendedRedundancyIgnore: SymbolExtendedRedundancyIgnore} {
		b, err := Symbol{Name: "x", Flags: SymbolFlagExtended, ExtendedFlags: sent}.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		if got, _, err := ParseSymbol(b); err != nil || got.Flags != SymbolFlagExtended || got.ExtendedFlags != want {
			t.Errorf("%#x: %+v, %v", sent, got, err)
		}
	}
	// The entry ends before the flags.
	short := bytes.Clone(b[:len(b)-1])
	le.PutUint32(short, uint32(len(short)))
	got, _, err = ParseSymbol(short)
	if err != nil || got.ExtendedFlags != ExtendedFlagsUnknown {
		t.Errorf("%+v, %v", got, err)
	}
	if _, err := got.Append(nil); !errors.Is(err, ErrUnsupportedType) {
		t.Error(err)
	}

	types := table(t)
	for _, c := range []struct {
		flags   uint32
		refused bool
	}{{0, false}, {SymbolExtendedRedundancyIgnore, false}, {SymbolExtendedPointer, true}, {SymbolExtendedOnlineChangePointer, true}, {ExtendedFlagsUnknown, true}} {
		s := Symbol{Name: "x", Type: "UDINT", Size: 4, DataType: 19, ExtendedFlags: c.flags}
		if _, err := types.EncodeSymbol(s, 1); errors.Is(err, ErrUnsupportedType) != c.refused {
			t.Errorf("%#x: %v", c.flags, err)
		}
		binding, err := Bind[uint32](types, s)
		if err != nil {
			t.Fatal(err)
		}
		if err := binding.Writable(); errors.Is(err, ErrUnsupportedType) != c.refused {
			t.Errorf("%#x: %v", c.flags, err)
		}
	}
}

func TestTypeTail(t *testing.T) {
	e := DataType{Name: "E", Type: "INT", DataType: 2, Size: 2, ExtendedFlags: 5, Targets: []GUID{{1}, {2}}, Enum: []EnumValue{
		{Name: "A", Value: int64(7), Comment: "seven", Attributes: []Attribute{{"a", "b"}, {"c", ""}}}, {Name: "B", Value: int64(8)}}}
	b, err := e.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	guids := "01" + strings.Repeat("00", 15) + "02" + strings.Repeat("00", 15)
	if tail := "05000000 0200" + guids + "1500 05 02 736576656e00 01 01 6100 6200"; !bytes.Contains(b, unhex(t, tail)) {
		t.Errorf("%x", b)
	}
	e.Flags = TypeFlagDataType | TypeFlagEnum | TypeFlagEnumInfo | TypeFlagTargets | TypeFlagExtended
	got, rest, err := ParseDataType(b)
	if err != nil || len(rest) > 0 || !reflect.DeepEqual(got, e) {
		t.Errorf("%+v, %v", got, err)
	}
	empty := DataType{Name: "P", Flags: TypeFlagDataType | TypeFlagExtended | TypeFlagTargets, Targets: []GUID{}}
	if b, err = empty.Append(nil); err != nil {
		t.Fatal(err)
	}
	if got, _, err := ParseDataType(b); err != nil || !reflect.DeepEqual(got, empty) {
		t.Errorf("%+v, %v", got, err)
	}

	head, err := DataType{Name: "E", Type: "INT", DataType: 2, Size: 2}.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	const names, info = "0100 01 4100 0700", "0600 01 00 6300"
	plain, full := EnumValue{Name: "A", Value: int64(7)}, EnumValue{Name: "A", Value: int64(7), Comment: "c"}
	for name, c := range map[string]struct {
		flags    uint32
		tail     string
		extended uint32
		targets  int
		enum     []EnumValue
	}{
		"more bytes in the entry of a name": {0, "09000000 0100" + strings.Repeat("11", 16) + "0800 01 00 6300 ffff", 9, 1, []EnumValue{full}},
		"earlier names":                     {TypeFlagRefactor, "09000000 0000" + info, ExtendedFlagsUnknown, -1, []EnumValue{plain}},
		"no flags":                          {0, "090000", ExtendedFlagsUnknown, -1, []EnumValue{plain}},
		"a target is missing":               {0, "09000000 0100 11", 9, -1, []EnumValue{plain}},
		"no comments":                       {0, "09000000 0000", 9, 0, []EnumValue{plain}},
		"a length of 1":                     {0, "09000000 0000 0100 01 00 6300", 9, 0, []EnumValue{plain}},
		"an attribute outside its entry":    {0, "09000000 0000 0600 01 01 6300 01 01 6100 6200", 9, 0, []EnumValue{plain}},
	} {
		b := append(bytes.Clone(head), unhex(t, names+c.tail)...)
		le.PutUint32(b, uint32(len(b)))
		le.PutUint32(b[28:], c.flags|TypeFlagEnum|TypeFlagEnumInfo|TypeFlagTargets|TypeFlagExtended)
		got, _, err := ParseDataType(b)
		if err != nil || got.ExtendedFlags != c.extended || (got.Targets == nil) != (c.targets < 0) || len(got.Targets) != max(c.targets, 0) || !reflect.DeepEqual(got.Enum, c.enum) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
		if _, err := got.Append(nil); errors.Is(err, ErrUnsupportedType) != (c.extended == ExtendedFlagsUnknown || c.targets < 0) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Nothing behind the names of what is no number can be found.
	b = append(bytes.Clone(head), unhex(t, names+"09000000")...)
	le.PutUint32(b, uint32(len(b)))
	le.PutUint32(b[24:], 65)
	le.PutUint32(b[28:], TypeFlagEnum|TypeFlagExtended)
	if got, _, err := ParseDataType(b); err != nil || got.Enum != nil || got.ExtendedFlags != ExtendedFlagsUnknown {
		t.Errorf("%+v, %v", got, err)
	}

	many, long := make([]Attribute, 256), strings.Repeat("x", 255)
	wide := make([]Attribute, 255)
	for i := range wide {
		wide[i] = Attribute{long, long}
	}
	for name, v := range map[string]EnumValue{
		"comment too long": {Comment: long + "x"}, "comment without a code": {Comment: "\u20ac"}, "256 attributes": {Attributes: many},
		"attribute too long": {Attributes: []Attribute{{long + "x", ""}}}, "too much of all": {Attributes: wide},
	} {
		v.Name, v.Value = "A", 1
		if _, err := (DataType{Name: "E", DataType: 2, Size: 2, Enum: []EnumValue{v}}).Append(nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
