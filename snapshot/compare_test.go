// SPDX-License-Identifier: MIT

package snapshot

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
)

func TestTypeDifference(t *testing.T) {
	symbol := func(typ string, size uint32) adscodec.Symbol {
		return adscodec.Symbol{Name: "Main.axis", Type: typ, Size: size, DataType: 65}
	}
	axis := symbol("ST_Axis", 32)
	x := table(t, axisTypes()...)
	for name, tt := range map[string]struct {
		edit func(list []adscodec.DataType)
		want string // "" for the same type
	}{
		"nothing":          {func([]adscodec.DataType) {}, ""},
		"comment":          {func(l []adscodec.DataType) { l[2].Comment, l[2].Members[0].Comment = "x", "y" }, ""},
		"upper case":       {func(l []adscodec.DataType) { l[2].Name, l[2].Members[0].Name = "st_axis", "MODE" }, ""},
		"order of names":   {func(l []adscodec.DataType) { l[0].Enum[0], l[0].Enum[1] = l[0].Enum[1], l[0].Enum[0] }, ""},
		"another pragma":   {func(l []adscodec.DataType) { l[2].Attributes = []adscodec.Attribute{{Name: "hide"}} }, ""},
		"announced":        {func(l []adscodec.DataType) { l[2].Flags |= adscodec.TypeFlagGUID | adscodec.TypeFlagMethods }, ""},
		"member name":      {func(l []adscodec.DataType) { l[2].Members[1].Name = "range" }, "member 2 is limits, and range"},
		"members swapped":  {func(l []adscodec.DataType) { m := l[2].Members; m[0], m[1] = m[1], m[0] }, "member 1 is"},
		"member type":      {func(l []adscodec.DataType) { l[2].Members[3].Type = "TOD" }, `Main.axis (ST_Axis).wait: type "TIME", and "TOD"`},
		"member offset":    {func(l []adscodec.DataType) { l[2].Members[3].Offset = 22 }, "wait: offset 24, and 22"},
		"a far offset":     {func(l []adscodec.DataType) { l[2].Members[3].Offset = 1 << 31 }, "wait: offset 24, and 2147483648"},
		"member size":      {func(l []adscodec.DataType) { l[2].Members[4].Size = 2 }, "raw: size 4, and 2"},
		"member data type": {func(l []adscodec.DataType) { l[2].Members[4].DataType = 19 }, "raw: data type 65, and 19"},
		"member flags":     {func(l []adscodec.DataType) { l[2].Members[0].Flags = adscodec.TypeFlagStatic }, "mode: flags 0x0, and 0x20000"},
		"lost member":      {func(l []adscodec.DataType) { l[2].Members = l[2].Members[:4] }, "there is no member raw there"},
		"lower bound":      {func(l []adscodec.DataType) { l[1].Dimensions[0].Lower = 0 }, "bounds [1..2], and [0..1]"},
		"enum name":        {func(l []adscodec.DataType) { l[0].Enum[1].Name = "run" }, "there is no on=1 there"},
		"enum value":       {func(l []adscodec.DataType) { l[0].Enum[1].Value = int64(2) }, "there is no on=1 there"},
		"new enum value": {func(l []adscodec.DataType) {
			l[0].Enum = append(l[0].Enum, adscodec.EnumValue{Name: "zero", Value: int64(0)})
		}, "there is a new zero=0 there"},
		"unread enum":    {func(l []adscodec.DataType) { l[0].Enum = nil }, "could not be read"},
		"encoding":       {func(l []adscodec.DataType) { l[2].Members[2].Attributes[0].Value = "ANSI" }, "tcencoding=UTF-8, and tcencoding=ANSI"},
		"unread pragmas": {func(l []adscodec.DataType) { l[2].Members[2].Attributes = nil }, "and unreadable there"},
		"a type is lost": {func(l []adscodec.DataType) { l[0].Name = "E_Other" }, "only one of the devices describes the type E_Mode"},
	} {
		list := axisTypes()
		tt.edit(list)
		got := TypeDifference(x, axis, table(t, list...), axis)
		// Only a structure without its unknown member can be the same.
		if tt.want == "" {
			tt.want = "raw: no device describes the type T_Unknown"
		}
		if !strings.Contains(got, tt.want) {
			t.Errorf("%s: %q, want %q", name, got, tt.want)
		}
	}

	known := axisTypes()
	known[2].Members = known[2].Members[:4]
	y := table(t, known...)
	if got := TypeDifference(y, axis, y, axis); got != "" {
		t.Error(got)
	}
	more := axisTypes()
	more[2].Members[4].Type, more[2].Members[4].Name = "UDINT", "more"
	if got := TypeDifference(y, axis, table(t, more...), axis); !strings.HasSuffix(got, "there is a member more there") {
		t.Error(got)
	}
	text := adscodec.Symbol{Name: "Main.name", Type: "STRING(9)", Size: 10, DataType: 30}
	utf8 := text
	utf8.Flags, utf8.Attributes = adscodec.SymbolFlagAttributes, []adscodec.Attribute{{Name: "TcEncoding", Value: "UTF-8"}}
	for _, tt := range []struct {
		a, b   *adscodec.Types
		x, y   adscodec.Symbol
		differ bool
	}{
		{y, y, text, text, false}, {y, y.WithUTF8Strings(), text, text, true}, {y, y.WithUnknownStrings(), text, text, true},
		{y, y.WithUTF8Strings(), utf8, utf8, false}, {y, y, text, utf8, true},
		{y, y, adscodec.Symbol{Type: "INT (0..5)", Size: 2, DataType: 2}, adscodec.Symbol{Type: "INT (0..6)", Size: 2, DataType: 2}, true},
		{y, y, adscodec.Symbol{Type: "INT (0..5)", Size: 2, DataType: 2}, adscodec.Symbol{Type: "INT (0..5)", Size: 2, DataType: 2}, false},
		{nil, y, adscodec.Symbol{Type: "INT", Size: 2, DataType: 2}, adscodec.Symbol{Type: "INT", Size: 2, DataType: 2}, false},
	} {
		if got := TypeDifference(tt.a, tt.x, tt.b, tt.y); (got != "") != tt.differ {
			t.Errorf("%s and %s: %q", tt.x.Type, tt.y.Type, got)
		}
	}
}

func TestDiff(t *testing.T) {
	variable := func(name string, b byte, missing string) Variable {
		v := Variable{Symbol: adscodec.Symbol{Name: name, Type: "SINT", Size: 1, DataType: 16}, Missing: missing}
		if missing == "" {
			v.Data = []byte{b}
		}
		return v
	}
	old := &Snapshot{Variables: []Variable{variable("M.same", 1, ""), variable("M.b", 1, ""), variable("M.gone", 1, ""), variable("M.typ", 1, ""), variable("M.no", 0, "left out"), variable("M.lost", 1, "")}}
	now := &Snapshot{Variables: []Variable{variable("M.new", 1, ""), variable("m.SAME", 1, ""), variable("M.b", 2, ""), variable("M.typ", 1, ""), variable("M.no", 1, ""), variable("M.lost", 0, "refused")}}
	now.Variables[3].Symbol.Type = "USINT"
	got := map[string]Status{}
	var names []string
	for _, d := range Diff(old, now) {
		got[d.Name] = d.Status
		names = append(names, d.Name)
	}
	if want := map[string]Status{"M.same": Same, "M.b": Differs, "M.gone": Missing, "M.typ": TypeChanged, "M.no": NoValue, "M.lost": Missing, "M.new": Extra}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v\nwant %v", got, want)
	}
	if want := []string{"M.b", "M.gone", "M.lost", "M.new", "M.no", "M.same", "M.typ"}; !reflect.DeepEqual(names, want) {
		t.Error(names)
	}
}

// A type is compared once for all the variables that have it, and each of them gets what
// was found, at its own place.
func TestDiffWalksATypeOnce(t *testing.T) {
	big := func(last string) *adscodec.Types {
		typ := adscodec.DataType{Name: "ST_Big", Size: 4, DataType: 65}
		for i := range 20000 {
			typ.Members = append(typ.Members, adscodec.DataType{Name: fmt.Sprintf("m%d", i), Type: "ST_In", Size: 4, DataType: 65})
		}
		return table(t, typ, adscodec.DataType{Name: "ST_In", Size: 4, DataType: 65, Members: []adscodec.DataType{{Name: "v", Type: last, Size: 4, DataType: 19}}})
	}
	of := func(types *adscodec.Types) *Snapshot {
		s := &Snapshot{Types: types}
		for i := range 2000 {
			s.Variables = append(s.Variables, Variable{Symbol: adscodec.Symbol{Name: fmt.Sprintf("Main.v%d", i), Type: "ST_Big", Size: 4, DataType: 65}, Data: make([]byte, 4)})
		}
		return s
	}
	for last, want := range map[string]Status{"UDINT": Same, "DWORD": TypeChanged, "T_None": TypeUnknown} {
		old, now := of(big("UDINT")), of(big(last))
		if last == "T_None" {
			old = of(big(last))
		}
		looked := testing.AllocsPerRun(1, func() {
			for _, d := range Diff(old, now) {
				if d.Status != want || want != Same && !strings.HasPrefix(d.Detail, d.Name+" (ST_Big).m0 (ST_In)") {
					t.Fatalf("%s: %+v", last, d)
				}
			}
		})
		if looked > 200_000 { // and not for each of the 2000 variables what the 20,000 members take
			t.Errorf("%s: %v allocations", last, looked)
		}
	}
}
