// SPDX-License-Identifier: MIT

package adscodec

import (
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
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

// Memory is no less than what an entry keeps, for the entries that keep the most for
// what they say: a client bounds with it what it keeps of the answers of a device.
func TestDataTypeMemory(t *testing.T) {
	names := func(n int) (out []EnumValue) {
		for i := range n {
			out = append(out, EnumValue{Value: int64(i % 100)})
		}
		return out
	}
	for name, e := range map[string]DataType{
		"nothing":            {},
		"a name":             {Name: "T", Type: "U"},
		"long names":         {Name: strings.Repeat("n", 250), Type: strings.Repeat("t", 250), Comment: strings.Repeat("c", 250)},
		"a member":           {Name: "T", Members: []DataType{{Name: "m", Type: "U", Size: 4}}},
		"members in members": {Name: "T", Members: []DataType{{Name: "a", Members: []DataType{{Name: "b", Members: []DataType{{Name: "c", Type: "U"}}}}}}},
		"an array":           {Name: "T", Type: "U", Size: 4, Dimensions: []Dimension{{0, 2}, {0, 2}}},
		"attributes":         {Name: "T", Attributes: make([]Attribute, 16000)},
		"names of numbers":   {Name: "T", Type: "SINT", DataType: 16, Size: 1, Enum: names(14400)},
		"a few of each": {Name: "T", Type: "DINT", DataType: 3, Size: 4, Enum: []EnumValue{{Name: "a", Value: int64(1), Comment: "c", Attributes: []Attribute{{"x", "y"}}}},
			Attributes: []Attribute{{"x", "y"}}, Methods: []Method{{Name: "M", ReturnType: "INT", Parameters: []Parameter{{Name: "p", Type: "INT", Attributes: []Attribute{{"x", ""}}}}}}},
	} {
		b, err := e.Append(nil)
		if err != nil {
			t.Fatal(name, err)
		}
		copies := max(64, 1<<19/len(b))
		var before, after runtime.MemStats
		kept := make([]DataType, copies)
		runtime.GC()
		runtime.ReadMemStats(&before)
		for i := range kept {
			if kept[i], _, err = ParseDataType(b); err != nil {
				t.Fatal(name, err)
			}
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		// The entries themselves are in the list, which was there before.
		each, says := (int(after.HeapAlloc)-int(before.HeapAlloc))/copies, kept[0].Memory()-pieceRoom(sizeOf[DataType]())
		t.Logf("%s: %d bytes in its answer, %d kept, %d estimated", name, len(b), each, says)
		if each > says || says > 4*each+256 {
			t.Errorf("%s: an entry keeps %d bytes, and Memory says %d", name, each, says)
		}
		runtime.KeepAlive(kept)
		// And each entry in memory of its own, as one that is kept alone.
		alone := make([]*DataType, copies)
		runtime.GC()
		runtime.ReadMemStats(&before)
		for i := range alone {
			e, _, err := ParseDataType(b)
			if err != nil {
				t.Fatal(name, err)
			}
			alone[i] = &e
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		if each, says := (int(after.HeapAlloc)-int(before.HeapAlloc))/copies, alone[0].Memory(); each > says {
			t.Errorf("%s: an entry alone keeps %d bytes, and Memory says %d", name, each, says)
		}
		runtime.KeepAlive(alone)
	}
	member := DataType{Name: "m", Type: "INT"}
	whole := DataType{Name: "T", Members: []DataType{member, member}}
	if n := whole.Memory(); n <= 2*member.Memory() || member.Memory() <= sizeOf[DataType]()+len("m")+len("INT") {
		t.Errorf("%d, and %d for each member", n, member.Memory())
	}
}

// The layout of an entry is the entry without its comments and its methods, of which
// nothing is made: it costs what it keeps, and says the same about the bytes of a value.
func TestParseDataTypeLayout(t *testing.T) {
	long := strings.Repeat("c", 250)
	e := DataType{Name: "T", Type: "DINT", DataType: 3, Size: 4, Comment: strings.Repeat("c", 20_000), Flags: TypeFlagMethods | TypeFlagEnum | TypeFlagEnumInfo | TypeFlagAttributes,
		Enum:       []EnumValue{{Name: "a", Value: int32(1), Comment: long, Attributes: []Attribute{{"x", "y"}}}, {Name: "b", Value: int32(2), Comment: long}},
		Attributes: []Attribute{{"x", "y"}},
		Methods:    []Method{{Name: "M", ReturnType: "INT", Comment: long, Parameters: []Parameter{{Name: "p", Type: "INT", Comment: long}}}, {Name: "N", Comment: long}},
		Members:    []DataType{{Name: "m", Type: "INT", Size: 2, Comment: long}}}
	b, err := e.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	whole, rest, err := ParseDataType(b)
	if err != nil || len(rest) != 0 || whole.Comment == "" || len(whole.Methods) != 2 || whole.Enum[0].Comment == "" {
		t.Fatalf("%+v, %v", whole, err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, rest, err := CodePageWindows1252.ParseDataTypeLayout(b)
	runtime.ReadMemStats(&after)
	if err != nil || len(rest) != 0 {
		t.Fatal(err)
	}
	want := whole
	want.Comment, want.Methods = "", nil
	want.Enum = slices.Clone(want.Enum)
	want.Enum[0].Comment, want.Enum[1].Comment = "", ""
	want.Members = []DataType{whole.Members[0]}
	want.Members[0].Comment = ""
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, want %+v", got, want)
	}
	if made := int(after.TotalAlloc - before.TotalAlloc); made > 2*got.Memory() || made > len(b)/4 {
		t.Errorf("%d bytes allocated for an entry of %d bytes that keeps %d at most", made, len(b), got.Memory())
	}
	// What is passed over has its length all the same: one that does not end in the
	// entry is no entry, and a comment of a name that does not end loses the comments.
	cut := slices.Clone(b)
	cut[typeFixed+len("T")+1+len("DINT")+1+20_000] = 'c' // the end of the comment
	if _, _, err := CodePage(0).ParseDataTypeLayout(cut); !errors.Is(err, ErrMalformed) {
		t.Error(err)
	}
	for i := len(b) - 1; i > len(b)-600; i-- { // in the comments of the names
		broken := slices.Clone(b)
		broken[i] ^= 0x55
		l, _, errLayout := CodePageWindows1252.ParseDataTypeLayout(broken)
		w, _, errWhole := CodePageWindows1252.ParseDataType(broken)
		if (errLayout == nil) != (errWhole == nil) {
			t.Fatalf("byte %d: %v, and with the comments %v", i, errLayout, errWhole)
		}
		if errWhole == nil && (len(l.Enum) != len(w.Enum) || len(l.Attributes) != len(w.Attributes)) {
			t.Fatalf("byte %d: %+v, and with the comments %+v", i, l, w)
		}
	}
}

// Entries counts the members that types inherit, and those that a device lists itself once.
func TestNewTypesEntries(t *testing.T) {
	bare := heirsOf(100, 50) // 51 types with 100 and 50 members, and 5000 that are inherited
	all, err := NewTypes(bare, TypeLimits{Memory: 64 << 20})
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		list  []DataType
		count int
	}{"inherited": {bare, 51 + 150 + 5000}, "listed": {all.List(), 51 + 150 + 5000}, "none": {bare[:1], 101}} {
		if _, err := NewTypes(tt.list, TypeLimits{Entries: tt.count}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := NewTypes(tt.list, TypeLimits{Entries: tt.count - 1}); !errors.Is(err, ErrTypeLimit) || !strings.Contains(err.Error(), "types and members") {
			t.Errorf("%s, one more: %v", name, err)
		}
	}
	if _, err := NewTypes(nil, TypeLimits{Entries: -1}); !errors.Is(err, ErrTypeLimit) {
		t.Error(err)
	}
}
