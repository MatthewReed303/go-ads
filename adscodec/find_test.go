// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestFind(t *testing.T) {
	types := table(t,
		DataType{Name: "Motor", DataType: 65, Size: 8, Members: []DataType{
			{Name: "speed", Type: "REAL", DataType: 4, Size: 4, Comment: "rpm"},
			{Name: "on", Type: "BOOL", DataType: 33, Size: 1, Offset: 4},
			{Name: "bit", Type: "BIT", DataType: 33, Size: 1, Offset: 41, Flags: TypeFlagBitValues},
			{Name: "target", Type: "REFERENCE TO Motor", DataType: 65, Offset: OffsetNone},
		}},
		DataType{Name: "Motors", Type: "Motor", DataType: 65, Size: 32, Dimensions: []Dimension{{1, 2}, {-1, 2}}},
		DataType{Name: "Plant", DataType: 65, Size: 48, Members: []DataType{
			{Name: "motors", Type: "Motors", DataType: 65, Size: 32}, {Name: "spare", Type: "Motor", DataType: 65, Size: 16, Offset: 32, Dimensions: []Dimension{{0, 2}}}}},
		DataType{Name: "Ragged", Type: "INT", DataType: 2, Size: 5, Dimensions: []Dimension{{0, 2}}},
	)
	symbols := []Symbol{{Name: "Main.speed", Type: "INT", Size: 2, Group: 1}, {Name: "Main.motor", Type: "Motor", Size: 8, Group: 1, Offset: 100}, {Name: "Main.plant", Type: "Plant", Size: 48, Group: 1, Offset: 200}, {Name: "G.ragged", Type: "Ragged", Size: 5}}
	for pattern, want := range map[string][]string{
		"main.SPEED":                  {"Main.speed"},
		"Main.*":                      {"Main.speed", "Main.motor", "Main.plant"},
		"*.?peed":                     {"Main.speed"},
		"Main.*.speed":                {"Main.motor.speed"},
		"Main.motor.*":                {"Main.motor.speed", "Main.motor.on"},
		"**.speed":                    {"Main.speed", "Main.motor.speed"},
		"Main.**.o*n":                 {"Main.motor.on"},
		"Main.plant.motors[*]":        {"Main.plant.motors[1,-1]", "Main.plant.motors[1,0]", "Main.plant.motors[2,-1]", "Main.plant.motors[2,0]"},
		"Main.plant.motors[2,*].on":   {"Main.plant.motors[2,-1].on", "Main.plant.motors[2,0].on"},
		"**.*[1].speed":               {"Main.plant.spare[1].speed"},
		"Main.motor.speed.*":          nil,
		"Main":                        nil,
		"":                            nil,
		"G.ragged[*]":                 nil,
		"Main.plant.spare":            {"Main.plant.spare"},
		"Main.**":                     {"Main.speed", "Main.motor", "Main.motor.speed", "Main.motor.on", "Main.plant", "Main.plant.motors", "Main.plant.spare"},
		"Main.motor.bit":              nil,
		"**.plant.**.spare[0].**.on*": {"Main.plant.spare[0].on"},
	} {
		var got []string
		for s, err := range types.Find(symbols, pattern) {
			if err != nil {
				t.Error(err)
			}
			got = append(got, s.Name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", pattern, got, want)
		}
	}
	for s := range types.Find(symbols, "main.plant.motors[2,0].speed") {
		if s.Type != "REAL" || s.Size != 4 || s.Group != 1 || s.Offset != 224 || s.DataType != 4 || s.Comment != "rpm" {
			t.Errorf("%+v", s)
		}
	}
	for _, pattern := range []string{"**", "**.motors[*].on", "Main.motor.**", "**.spare[*]"} {
		n := 0
		for range types.Find(symbols, pattern) {
			n++
			break
		}
		if n != 1 {
			t.Errorf("%s: %d", pattern, n)
		}
	}
}

// A few entries can describe more parts than anybody can look at.
func TestFindLimit(t *testing.T) {
	list := []DataType{{Name: "T0", DataType: 65, Size: 1, Members: []DataType{{Name: "n", Type: "SINT", DataType: 16, Size: 1}}},
		{Name: "Wide", Type: "T0", DataType: 65, Size: 1 << 30, Dimensions: []Dimension{{0, 1 << 30}}}}
	for i := range 28 {
		part := DataType{Name: "a", Type: fmt.Sprint("T", i), DataType: 65, Size: 1 << i}
		other := part
		other.Name, other.Offset = "b", part.Size
		list = append(list, DataType{Name: fmt.Sprint("T", i+1), DataType: 65, Size: 2 << i, Members: []DataType{part, other}})
	}
	types, err := NewTypes(list, TypeLimits{Values: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		symbol  Symbol
		pattern string
	}{{Symbol{Name: "deep", Type: "T28", Size: 1 << 28}, "**.none"}, {Symbol{Name: "wide", Type: "Wide", Size: 1 << 30}, "wide[*].none"}} {
		n := 0
		var last error
		for _, last = range types.Find([]Symbol{c.symbol, {Name: "none"}}, c.pattern) {
			n++
		}
		if n != 1 || !errors.Is(last, ErrTypeLimit) {
			t.Errorf("%s: %d results, %v", c.symbol.Name, n, last)
		}
	}
}

func TestHandleInfo(t *testing.T) {
	want := HandleInfo{Handle: 7, Size: 8, Decoration: 9, Type: "ST_\u20ac"}
	b, err := CodePageWindows1252.AppendHandleInfo(nil, want)
	if err != nil || !bytes.Equal(b, []byte{7, 0, 0, 0, 8, 0, 0, 0, 9, 0, 0, 0, 4, 0, 'S', 'T', '_', 0x80, 0}) {
		t.Fatalf("%x, %v", b, err)
	}
	if got, err := CodePageWindows1252.ParseHandleInfo(b); err != nil || got != want {
		t.Errorf("%+v, %v", got, err)
	}
	for n := range b {
		if _, err := CodePageWindows1252.ParseHandleInfo(b[:n]); !errors.Is(err, ErrMalformed) {
			t.Errorf("%d bytes: %v", n, err)
		}
	}
	if _, err := CodePageWindows1252.AppendHandleInfo(nil, HandleInfo{Type: "\u4e2d"}); err == nil {
		t.Error("a name that the code page does not have")
	}
	if _, err := CodePageUTF8.AppendHandleInfo(nil, HandleInfo{Type: string(make([]byte, 1<<16))}); err == nil {
		t.Error("a name that is too long")
	}
	if _, err := CodePageUTF8.AppendHandleInfo(nil, HandleInfo{Type: string(bytes.Repeat([]byte{'a'}, 1<<16))}); !errors.Is(err, ErrMalformed) {
		t.Error("a name that is too long")
	}
}

func FuzzFind(f *testing.F) {
	f.Add("Main.*.speed", "Main.a")
	f.Add("**.a**b.**", "a.b.c")
	f.Fuzz(func(t *testing.T, pattern, name string) {
		types := mapped(t)
		for s := range types.Find([]Symbol{{Name: name, Type: "S", Size: 112}}, pattern) {
			if s.Offset+s.Size > 112 {
				t.Errorf("%+v", s)
			}
		}
		found := false
		for range types.Find([]Symbol{{Name: name}}, "**") {
			found = true
		}
		if !found {
			t.Errorf("%q does not match everything", name)
		}
	})
}

func TestChildren(t *testing.T) {
	types := table(t,
		DataType{Name: "Motor", DataType: 65, Size: 8, Members: []DataType{
			{Name: "speed", Type: "REAL", DataType: 4, Size: 4, Comment: "rpm"},
			{Name: "on", Type: "BIT", DataType: 33, Size: 1, Offset: 41, Flags: TypeFlagBitValues},
			{Name: "target", Type: "REFERENCE TO Motor", DataType: 65, Offset: OffsetNone},
			{Name: "late", Type: "DINT", DataType: 3, Size: 4, Offset: 6},
			{Name: "last", Type: "INT", DataType: 2, Size: 2, Offset: 6},
		}},
		DataType{Name: "Motors", Type: "Motor", DataType: 65, Size: 24, Dimensions: []Dimension{{1, 3}}},
	)
	motor := Symbol{Name: "M.motor", Type: "Motor", Size: 8, Group: GroupMemory, Offset: 100, Attributes: []Attribute{{Name: "x"}}}
	for name, c := range map[string]struct {
		symbol Symbol
		stop   int
		want   []string
	}{
		"structure":     {motor, 9, []string{"M.motor.speed 4 100", "M.motor.on 1 100", "M.motor.late 0 100", "M.motor.last 2 106"}},
		"first member":  {motor, 1, []string{"M.motor.speed 4 100"}},
		"array":         {Symbol{Name: "M.all", Type: "Motors", Size: 24, Offset: 8}, 9, []string{"M.all[1] 8 8", "M.all[2] 8 16", "M.all[3] 8 24"}},
		"first element": {Symbol{Name: "M.all", Type: "Motors", Size: 24, Offset: 8}, 1, []string{"M.all[1] 8 8"}},
		"number":        {Symbol{Name: "M.n", Type: "INT", Size: 2}, 9, nil},
		"undescribed":   {Symbol{Name: "M.n", Type: "Nobody", Size: 2}, 9, nil},
	} {
		var got []string
		for part := range types.Children(c.symbol) {
			if part.Flags&SymbolFlagBitValue != 0 { // its address is that of the bit
				part.Offset = c.symbol.Offset
			}
			if got = append(got, fmt.Sprintf("%s %d %d", part.Name, part.Size, part.Offset)); len(part.Attributes) > 0 || len(got) == c.stop {
				break
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A size that the int of a platform cannot hold arrives below zero: it is refused, and is
// not divided into elements of a size below zero.
func TestElementsSize(t *testing.T) {
	two := []Dimension{{0, 2}}
	for _, c := range []struct {
		dimensions []Dimension
		size       int
		n, each    int
		ok         bool
	}{
		{two, 8, 2, 4, true}, {two, 2, 2, 1, true}, {[]Dimension{{0, 0}}, 0, 0, 0, true}, {[]Dimension{{1, 2}, {0, 3}}, 12, 6, 2, true},
		{two, 0, 0, 0, false}, {two, 1, 0, 0, false}, {two, 7, 0, 0, false},
		{two, -8, 0, 0, false}, {two, -1, 0, 0, false}, {[]Dimension{{0, 0}}, -1, 0, 0, false}, {nil, -4, 0, 0, false},
		{two, math.MinInt, 0, 0, false}, {two, math.MinInt32, 0, 0, false}, {[]Dimension{{0, 1 << 30}}, math.MinInt32, 0, 0, false},
	} {
		n, each, err := elements(c.dimensions, c.size)
		if n != c.n || each != c.each || (err == nil) != c.ok || err != nil && !errors.Is(err, ErrMalformed) {
			t.Errorf("%v in %d bytes: %d of %d, %v", c.dimensions, c.size, n, each, err)
		}
	}
}

// An entry of a type table can say 2 GiB and more. Where an int has 32 bits, nothing is
// found in such an array; nowhere does an element get another size than its type has.
func TestFindSize(t *testing.T) {
	for _, size := range []uint32{1 << 20, math.MaxInt32 - 1, 1 << 31, math.MaxUint32 - 1} {
		list := []DataType{{Name: "Far", Type: "INT", DataType: 2, Size: size, Dimensions: []Dimension{{0, size / 2}}}}
		types, err := NewTypes(list, TypeLimits{Values: 100})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		var last error
		for s, err := range types.Find([]Symbol{{Name: "far", Type: "Far", Size: size}}, "far[*]") {
			if last = err; err == nil && s.Size != 2 || err == nil && uint64(s.Offset) != 2*uint64(n) {
				t.Fatalf("%d bytes: element %d has %d bytes at %d", size, n, s.Size, s.Offset)
			}
			n++
		}
		if fits := uint64(size) <= math.MaxInt; fits && (n != 100 || !errors.Is(last, ErrTypeLimit)) || !fits && n != 0 {
			t.Errorf("%d bytes: %d results, %v", size, n, last)
		}
	}
}

// Child gives each part that Children gives, by its name alone, and nothing else.
func TestChild(t *testing.T) {
	types := table(t,
		DataType{Name: "Motor", DataType: 65, Size: 8, Members: []DataType{
			{Name: "speed", Type: "REAL", DataType: 4, Size: 4, Comment: "rpm", Attributes: []Attribute{{Name: "unit"}}},
			{Name: "on", Type: "BIT", DataType: 33, Size: 1, Offset: 41, Flags: TypeFlagBitValues},
			{Name: "target", Type: "REFERENCE TO Motor", DataType: 65, Offset: OffsetNone},
			{Name: "late", Type: "DINT", DataType: 3, Size: 4, Offset: 6},
		}},
		DataType{Name: "Grid", Type: "Motor", DataType: 65, Size: 48, Dimensions: []Dimension{{-1, 3}, {5, 2}}},
		DataType{Name: "Wrong", Type: "Motor", DataType: 65, Size: 4, Dimensions: []Dimension{{0, 3}}},
	)
	motor := Symbol{Name: "M.motor", Type: "Motor", Size: 8, Group: GroupMemory, Offset: 100, Attributes: []Attribute{{Name: "x"}}}
	grid := Symbol{Name: "M.grid", Type: "Grid", Size: 48, Group: GroupMemory, Offset: 8}
	for _, s := range []Symbol{motor, grid} {
		n := 0
		for want := range types.Children(s) {
			n++
			rest := want.Name[len(s.Name):]
			if got, ok := types.Child(s, strings.ToUpper(rest)); !ok || !reflect.DeepEqual(got, want) {
				t.Errorf("%s: %+v, %t, and Children has %+v", want.Name, got, ok, want)
			}
		}
		if n < 3 {
			t.Error(s.Name, n)
		}
	}
	for _, c := range []struct {
		s    Symbol
		rest string
	}{
		{motor, ""}, {motor, "."}, {motor, ".none"}, {motor, ".target"}, {motor, "[0]"}, {motor, "speed"},
		{grid, "[0]"}, {grid, "[0,5,1]"}, {grid, "[2,5]"}, {grid, "[-2,5]"}, {grid, "[0,7]"}, {grid, "[0,4]"}, {grid, "[00,5]"}, {grid, "[+1,5]"}, {grid, "[x,5]"},
		{grid, ".speed"}, {grid, "[0,5"}, {grid, "0,5]"}, {grid, "[]"}, {grid, "[99999999999999999999,5]"},
		{Symbol{Name: "M.n", Type: "INT", Size: 2}, ".x"}, {Symbol{Name: "M.w", Type: "Wrong", Size: 4}, "[0]"},
	} {
		if got, ok := types.Child(c.s, c.rest); ok {
			t.Errorf("%s%s: %+v", c.s.Name, c.rest, got)
		}
	}
	if got, ok := types.Child(grid, "[1,6]"); !ok || got.Name != "M.grid[1,6]" || got.Offset != 8+5*8 || got.Size != 8 || got.Type != "Motor" {
		t.Errorf("%+v, %t", got, ok)
	}
}
