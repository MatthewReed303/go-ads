// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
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
