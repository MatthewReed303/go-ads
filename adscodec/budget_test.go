// SPDX-License-Identifier: MIT

package adscodec

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unsafe"
)

// The estimates are not below what the structures take.
func TestMemoryEstimates(t *testing.T) {
	for name, x := range map[string][2]uintptr{
		"DataType":  {unsafe.Sizeof(DataType{}), entryMemory},
		"EnumValue": {unsafe.Sizeof(EnumValue{}) + 8, enumMemory}, // and the value that it points to
		"Attribute": {unsafe.Sizeof(Attribute{}), attributeMemory},
		"Method":    {unsafe.Sizeof(Method{}), methodMemory},
		"Parameter": {unsafe.Sizeof(Parameter{}), parameterMemory},
		"resolved":  {unsafe.Sizeof(resolved{}) + 16 + 8, nameMemory}, // with its key, in a map
	} {
		if x[0] > x[1] {
			t.Errorf("%s takes %d bytes, and counts as %d", name, x[0], x[1])
		}
	}
	e := DataType{Name: "E", Type: "INT", Comment: "c", Dimensions: []Dimension{{}}, Targets: []GUID{{}}, Attributes: []Attribute{{"a", "bc"}},
		Methods: []Method{{Name: "M", Comment: "c", ReturnType: "INT", Parameters: []Parameter{{Name: "p", Type: "INT", Comment: "c", Attributes: []Attribute{{"x", "y"}}}}}},
		Enum:    []EnumValue{{Name: "one", Comment: "c", Attributes: []Attribute{{"x", "y"}}}}, Members: []DataType{{Name: "m"}}}
	own := entryMemory + 5 + 8 + 16 + (attributeMemory + 3) + (methodMemory + 5) + (parameterMemory + 5 + attributeMemory + 2) + (enumMemory + 4 + attributeMemory + 2)
	if e.own() != own || e.memory() != own+entryMemory+1 {
		t.Error(e.own(), own, e.memory())
	}
}

// A table whose bytes stand for many times their size in memory is refused while it is
// decoded: an enumeration with tens of thousands of names of no length.
func TestParseDataTypesMemory(t *testing.T) {
	enum := DataType{Name: "E", Type: "USINT", Size: 1, DataType: 17, Flags: TypeFlagEnum}
	for i := range 60000 {
		enum.Enum = append(enum.Enum, EnumValue{Value: uint64(i % 256)})
	}
	b, err := enum.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	if most := parseMemoryBase + parseMemoryFactor*len(b); enum.own() <= most {
		t.Fatalf("%d bytes stand for %d, and %d are allowed", len(b), enum.own(), most)
	}
	if _, _, err := ParseDataType(b); !errors.Is(err, ErrTypeLimit) || !strings.Contains(err.Error(), "memory") {
		t.Error(err)
	}
	if _, err := ParseDataTypes(b, 1); !errors.Is(err, ErrTypeLimit) {
		t.Error(err)
	}
	// As a member of a structure too: the room is that of the whole table.
	whole, err := DataType{Name: "S", Size: 1, Members: []DataType{enum}}.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseDataTypes(whole, 1); !errors.Is(err, ErrTypeLimit) {
		t.Error(err)
	}
	// An enumeration with names as a program has them is far from it.
	enum.Enum = enum.Enum[:0]
	for i := range 60000 {
		enum.Enum = append(enum.Enum, EnumValue{Name: fmt.Sprintf("eState_%d", i), Value: uint64(i % 256)})
	}
	if b, err = enum.Append(nil); err != nil {
		t.Fatal(err)
	}
	if list, err := ParseDataTypes(b, 1); err != nil || len(list[0].Enum) != 60000 {
		t.Error(err)
	}
}

// heirsOf returns a structure with members, and types that extend it by one member each.
func heirsOf(members, heirs int) []DataType {
	base := DataType{Name: "Base", Size: uint32(members)}
	for i := range members {
		base.Members = append(base.Members, DataType{Name: fmt.Sprintf("m%d", i), Type: "BYTE", Size: 1, Offset: uint32(i)})
	}
	list := []DataType{base}
	for i := range heirs {
		list = append(list, DataType{Name: fmt.Sprintf("Heir%d", i), Type: "Base", Size: uint32(members + 1),
			Members: []DataType{{Name: "own", Type: "BYTE", Size: 1, Offset: uint32(members)}}})
	}
	return list
}

// A table in which many types extend one with many members takes the memory of all those
// members once for each of them. NewTypes stops before it has taken it.
func TestNewTypesMemory(t *testing.T) {
	list := heirsOf(500, 100)
	if _, err := NewTypes(list, TypeLimits{}); !errors.Is(err, ErrTypeLimit) || !strings.Contains(err.Error(), "inherits") {
		t.Error(err)
	}
	types, err := NewTypes(list, TypeLimits{Memory: 64 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := types.Lookup("Heir99"); len(e.Members) != 501 {
		t.Error(len(e.Members))
	}
	// What a program has is far from the default: a few types that extend one.
	if _, err := NewTypes(heirsOf(500, 5), TypeLimits{}); err != nil {
		t.Error(err)
	}
	if _, err := NewTypes(nil, TypeLimits{Memory: -1}); !errors.Is(err, ErrTypeLimit) {
		t.Error(err)
	}
	// Each step of NewTypes counts: with less and less room, it fails earlier.
	small := heirsOf(3, 2)
	small = append(small, DataType{Name: "E", Type: "INT", Size: 2, Enum: []EnumValue{{Name: "a", Value: int64(1)}, {Name: "b", Value: int64(2)}}})
	failures := map[string]bool{}
	for room := 1; ; room += 8 {
		_, err := NewTypes(small, TypeLimits{Memory: room})
		if err == nil {
			break
		}
		if !errors.Is(err, ErrTypeLimit) {
			t.Fatal(err)
		}
		text := err.Error()
		failures[text[:strings.LastIndex(text, " takes more")]] = true
	}
	for _, want := range []string{"the type table", `"Heir0" with the members that it inherits`, "the index of the type table"} {
		if !failures[ErrTypeLimit.Error()+": "+want] {
			t.Errorf("no failure of %s in %v", want, failures)
		}
	}
}

// Memory is the estimate that the limits of a table go by, members included.
func TestDataTypeMemory(t *testing.T) {
	member := DataType{Name: "m", Type: "INT"}
	whole := DataType{Name: "T", Members: []DataType{member, member}, Enum: make([]EnumValue, 3)}
	if alone, n := (DataType{Name: "T", Enum: make([]EnumValue, 3)}).Memory(), whole.Memory(); n != alone+2*member.Memory() || member.Memory() <= len("m")+len("INT") {
		t.Errorf("%d, of which %d without members and %d for each member", n, alone, member.Memory())
	}
}
