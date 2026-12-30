// SPDX-License-Identifier: MIT

package adscodec

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

type power int16

func (power) ADSType() string { return "ENUM INT (Off=0, On=1)" }

type count uint16

func (count) ADSType() string { return "INT" }

func texts(t testing.TB) *Types {
	enc := []Attribute{{Name: "TcEncoding", Value: "UTF-8"}}
	return table(t,
		DataType{Name: "E", Type: "INT", DataType: 2, Size: 2, Enum: []EnumValue{{Name: "On", Value: int64(1)}, {Name: "Off", Value: int64(0)}}},
		DataType{Name: "Signed", Type: "INT", DataType: 2, Size: 2, Enum: []EnumValue{{Name: "b", Value: int64(5)}, {Name: "a", Value: int64(5)}, {Name: "low", Value: int64(-3)}}},
		DataType{Name: "Mode", Type: "E", DataType: 2, Size: 2},
		DataType{Name: "INT (-1..5)", Type: "INT", DataType: 2, Size: 2}, DataType{Name: "INT (0..gvl.Max)", Type: "INT", DataType: 2, Size: 2},
		DataType{Name: "Level", Type: "INT (-1..5)", DataType: 2, Size: 2},
		DataType{Name: "S", DataType: 65, Size: 4, Members: []DataType{{Name: "a", Type: "INT", DataType: 2, Size: 2}, {Name: "b", Type: "INT", DataType: 2, Size: 2, Offset: 2}}},
		DataType{Name: "U", DataType: 65, Size: 2, Members: []DataType{{Name: "a", Type: "INT", DataType: 2, Size: 2}, {Name: "b", Type: "UINT", DataType: 18, Size: 2}}},
		DataType{Name: "Grid", Type: "E", DataType: 2, Size: 12, Dimensions: []Dimension{{0, 2}, {-1, 3}}},
		DataType{Name: "Names", Type: "STRING(3)", DataType: 30, Size: 8, Dimensions: []Dimension{{1, 2}}},
		DataType{Name: "Tagged", Type: "STRING(3)", DataType: 30, Size: 4, Attributes: enc, Flags: TypeFlagAttributes},
		DataType{Name: "Number", DataType: 3, Size: 4}, DataType{Name: "Raw", DataType: 65, Size: 7},
		DataType{Name: VariantType, DataType: 65, Size: 16}, DataType{Name: "Ref", Type: "INT", DataType: 2, Size: 4, Flags: 1 << 2},
	)
}

func TestTypeText(t *testing.T) {
	types := texts(t)
	enc := []Attribute{{Name: "TcEncoding", Value: "UTF-8"}}
	for _, c := range []struct {
		item DataType
		want string
	}{
		{DataType{Type: "bool", Size: 1}, "BOOL"}, {DataType{Type: "BIT", DataType: 33, Size: 1, Flags: TypeFlagBitValues}, "BOOL"},
		{DataType{Type: "SINT", Size: 1}, "SINT"}, {DataType{Type: "INT", Size: 2}, "INT"}, {DataType{Type: "DINT", Size: 4}, "DINT"}, {DataType{Type: "LINT", Size: 8}, "LINT"},
		{DataType{Type: "BYTE", Size: 1}, "USINT"}, {DataType{Type: "WORD", Size: 2}, "UINT"}, {DataType{Type: "DWORD", Size: 4}, "UDINT"}, {DataType{Type: "LWORD", Size: 8}, "ULINT"},
		{DataType{Type: "REAL", Size: 4}, "REAL"}, {DataType{Type: "LREAL", Size: 8}, "LREAL"},
		{DataType{Type: "TIME", Size: 4}, "TIME"}, {DataType{Type: "LTIME", Size: 8}, "LTIME"}, {DataType{Type: "TOD", Size: 4}, "TIME_OF_DAY"}, {DataType{Type: "LTOD", Size: 8}, "LTIME_OF_DAY"},
		{DataType{Type: "DATE", Size: 4}, "DATE"}, {DataType{Type: "LDATE", Size: 8}, "LDATE"}, {DataType{Type: "DT", Size: 4}, "DATE_AND_TIME"}, {DataType{Type: "LDT", Size: 8}, "LDATE_AND_TIME"},
		{DataType{Type: "STRING", Size: 81}, "STRING(80)"}, {DataType{Type: "STRING(3)", Size: 4, Attributes: enc}, "STRING(3) UTF-8"}, {DataType{Type: "WSTRING(3)", Size: 8}, "WSTRING(3)"},
		{DataType{Type: "STRING(3)", Size: 4, Flags: TypeFlagAttributes}, "STRING(3) ?"}, {DataType{Type: "Tagged", Size: 4}, "STRING(3) ?"}, {DataType{Type: "Tagged", Size: 4, Attributes: enc}, "STRING(3) UTF-8"},
		{DataType{Type: "E", Size: 2}, "ENUM INT (Off=0, On=1)"}, {DataType{Type: "Mode", Size: 2}, "ENUM INT (Off=0, On=1)"}, {DataType{Type: "Signed", Size: 2}, "ENUM INT (low=-3, a=5, b=5)"},
		{DataType{Type: "Level", Size: 2}, "INT (-1..5)"}, {DataType{Type: "INT (0..gvl.Max)", Size: 2}, "INT (0..GVL.MAX)"},
		{DataType{Type: "S", Size: 4}, "STRUCT"}, {DataType{Type: "U", Size: 2}, "UNION"}, {DataType{Type: "Ref", Size: 4}, "POINTER"}, {DataType{Type: "POINTER TO INT", Size: 4}, "POINTER"},
		{DataType{Type: "Grid", Size: 12}, "ARRAY [0..1, -1..1] OF ENUM"}, {DataType{Type: "Names", Size: 8}, "ARRAY [1..2] OF STRING(3)"},
		{DataType{Type: "Level", Size: 4, Dimensions: []Dimension{{1, 2}}}, "ARRAY [1..2] OF INT (-1..5)"}, {DataType{Type: "S", Size: 8, Dimensions: []Dimension{{1, 2}}}, "ARRAY [1..2] OF STRUCT"},
		{DataType{Type: "Grid", Size: 24, Dimensions: []Dimension{{5, 2}}}, "ARRAY [5..6] OF ARRAY [0..1, -1..1] OF ENUM"},
		{DataType{Type: "Number", Size: 4}, "DINT"}, {DataType{Type: "Nowhere", DataType: 5, Size: 8}, "LREAL"},
	} {
		if got, err := types.TypeText(c.item); err != nil || got != c.want {
			t.Errorf("%s: %q, %v, want %q", c.item.Type, got, err, c.want)
		}
	}
	for _, bad := range []DataType{{Type: "Raw", Size: 7}, {Type: VariantType, Size: 16}, {Type: "Nowhere", DataType: 65, Size: 3}, {Type: "INT", Size: 5, Dimensions: []Dimension{{0, 2}}}, {Type: "Raw", Size: 14, Dimensions: []Dimension{{0, 2}}}, {Type: "INT", Size: maxSize + 1, Dimensions: []Dimension{{0, 1}}}} {
		if got, err := types.TypeText(bad); err == nil {
			t.Errorf("%s: %q", bad.Type, got)
		}
	}
	var none *Types
	if got, err := none.TypeText(DataType{Type: "INT", Size: 2}); got != "INT" || err != nil {
		t.Errorf("without a table: %q, %v", got, err)
	}
	if err := none.CheckType(Symbol{Type: "INT", Size: 2}, "INT"); err != nil {
		t.Error(err)
	}
}

func TestCheckType(t *testing.T) {
	types := texts(t)
	for _, c := range []struct {
		symbol Symbol
		want   string
		fits   bool
	}{
		{Symbol{Type: "INT", Size: 2}, "INT", true}, {Symbol{Type: "INT", Size: 2}, "UINT", false}, {Symbol{Type: "E", Size: 2}, "enum int (OFF=0, on=1)", true},
		{Symbol{Type: "E", Size: 2}, "ENUM INT (Off=0, On=2)", false}, {Symbol{Type: "STRING(3)", Size: 4}, "STRING(4)", false}, {Symbol{Type: "STRING(3)", Size: 4}, "STRING(3) UTF-8", false},
		{Symbol{Type: "Tagged", Size: 4}, "STRING(3) UTF-8", true}, {Symbol{Type: "Tagged", Size: 4}, "STRING(3)", true}, {Symbol{Type: "Tagged", Size: 4}, "STRING(4)", false}, {Symbol{Type: "STRING(3)", Size: 4}, "STRING(3) ?", true},
	} {
		err := types.CheckType(c.symbol, c.want)
		if (err == nil) != c.fits || err != nil && !errors.Is(err, ErrMapping) {
			t.Errorf("%s for %s: %v", c.symbol.Type, c.want, err)
		}
	}
	if err := types.CheckType(Symbol{Type: "Raw", Size: 7}, "INT"); !errors.Is(err, ErrUnsupportedType) {
		t.Error(err)
	}
	// The error of a long enumeration shows where it differs, and stays short.
	long := "ENUM INT (" + strings.Repeat("ä=1, ", 5000)
	if err := sameText(long+"x=2)", long+"x=3)"); err == nil || len(err.Error()) > 700 || !strings.Contains(err.Error(), "x=3") {
		t.Errorf("%v", err)
	}
	if err := sameText("ENUM INT (z=1"+long, long); err == nil || len(err.Error()) > 700 || !strings.Contains(err.Error(), "z=1") {
		t.Errorf("%v", err)
	}
}

// A Go type can hold a value that means something else. What a tag or the type itself
// says about the PLC type finds that before a value is converted.
func TestBindTypeText(t *testing.T) {
	member := func(name, typ string, id, size, at uint32, d ...Dimension) DataType {
		return DataType{Name: name, Type: typ, DataType: id, Size: size, Offset: at, Dimensions: d}
	}
	device := func(change func(members []DataType)) *Types {
		m := []DataType{member("state", "E", 2, 2, 0), member("list", "INT", 2, 4, 2, Dimension{1, 2}), member("text", "STRING(3)", 30, 4, 6), member("wait", "TIME", 19, 4, 12), member("level", "INT (0..9)", 2, 2, 16), member("states", "E", 2, 4, 18, Dimension{0, 2})}
		change(m)
		return table(t, DataType{Name: "S", DataType: 65, Size: 32, Members: m},
			DataType{Name: "E", Type: "INT", DataType: 2, Size: 2, Enum: []EnumValue{{Name: "Off", Value: int64(0)}, {Name: "On", Value: int64(1)}}},
			DataType{Name: "E2", Type: "INT", DataType: 2, Size: 2, Enum: []EnumValue{{Name: "On", Value: int64(0)}, {Name: "Off", Value: int64(1)}}},
			DataType{Name: "INT (0..9)", Type: "INT", DataType: 2, Size: 2}, DataType{Name: "INT (0..8)", Type: "INT", DataType: 2, Size: 2})
	}
	type generated struct {
		State  power
		List   [2]int16      `ads:"list,type=ARRAY [1..2] OF INT"`
		Text   string        `ads:"text,type=STRING(3)"`
		Wait   time.Duration `ads:",type=TIME"`
		Level  int16         `ads:"level,type=INT (0..9)"`
		States [2]power
	}
	s := Symbol{Name: "Main.s", Type: "S", DataType: 65, Size: 32}
	for name, c := range map[string]struct {
		change func(m []DataType)
		bad    string // the member that is refused
	}{
		"same":          {func([]DataType) {}, ""},
		"moved":         {func(m []DataType) { m[0].Offset, m[1].Offset = 24, 26; slices.Reverse(m) }, ""},
		"names":         {func(m []DataType) { m[0].Type = "E2" }, "S.state"},
		"no enum":       {func(m []DataType) { m[0].Type = "INT" }, "S.state"},
		"names in list": {func(m []DataType) { m[5].Type = "E2" }, "S.states"},
		"bounds":        {func(m []DataType) { m[1].Dimensions = []Dimension{{0, 2}} }, "S.list"},
		"length":        {func(m []DataType) { m[2].Type, m[2].Size = "STRING(4)", 5 }, "S.text"},
		"encoding":      {func(m []DataType) { m[2].Attributes = []Attribute{{Name: "TcEncoding", Value: "UTF-8"}} }, "S.text"},
		"clock":         {func(m []DataType) { m[3].Type = "TOD" }, "S.wait"},
		"range":         {func(m []DataType) { m[4].Type = "INT (0..8)" }, "S.level"},
	} {
		_, err := Bind[generated](device(c.change), s)
		if c.bad == "" && err != nil || c.bad != "" && (!errors.Is(err, ErrMapping) || !strings.Contains(fmt.Sprint(err), c.bad)) {
			t.Errorf("%s: %v", name, err)
		}
	}
	types := device(func([]DataType) {})
	if _, err := Bind[power](types, Symbol{Name: "e", Type: "E2", DataType: 2, Size: 2}); !errors.Is(err, ErrMapping) {
		t.Errorf("a symbol: %v", err)
	}
	if _, err := Bind[count](types, Symbol{Name: "e", Type: "INT", DataType: 2, Size: 2}); !errors.Is(err, ErrMapping) {
		t.Errorf("a type that says INT and cannot hold one: %v", err)
	}
	if _, err := Bind[power](types, Symbol{Name: "e", Type: "Nothing", DataType: 65, Size: 3}); !errors.Is(err, ErrUnsupportedType) {
		t.Errorf("a type that nothing describes: %v", err)
	}
	type empty struct {
		State any `ads:"state,type="`
	}
	if _, err := Bind[empty](types, s); !errors.Is(err, ErrMapping) || !strings.Contains(err.Error(), "option") {
		t.Errorf("a tag without a type: %v", err)
	}
}

// A type that nothing describes is no match for a Go type that says what it was made for.
func TestBindWithoutText(t *testing.T) {
	if _, err := Bind[power](texts(t), Symbol{Name: "x", Type: "Raw", DataType: 65, Size: 7}); !errors.Is(err, ErrUnsupportedType) {
		t.Error(err)
	}
}
