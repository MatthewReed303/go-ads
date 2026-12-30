// SPDX-License-Identifier: MIT

package tmcgen

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/internal/measure"
	"github.com/otfabric/go-ads/tmc"
)

// stubs are the packages that generated code needs, as far as it needs them.
var stubs = func() map[string]*types.Package {
	out := map[string]*types.Package{}
	for path, source := range map[string]string{
		"fmt":                               "package fmt\nfunc Sprintf(string, ...any) string { return \"\" }",
		"time":                              "package time\ntype Duration int64\ntype Time struct{}",
		"github.com/otfabric/go-ads/client": "package client\ntype Symbol[T any] struct{}\ntype ReadOnlySymbol[T any] struct{}\nfunc NewSymbol[T any](n, t string) (s Symbol[T]) { return }\nfunc NewReadOnlySymbol[T any](n, t string) (s ReadOnlySymbol[T]) { return }",
	} {
		set := token.NewFileSet()
		f, err := parser.ParseFile(set, path, source, 0)
		if err != nil {
			panic(err)
		}
		if out[path], err = new(types.Config).Check(path, set, []*ast.File{f}, nil); err != nil {
			panic(err)
		}
	}
	return out
}()

type importer struct{}

func (importer) Import(path string) (*types.Package, error) {
	if p, ok := stubs[path]; ok {
		return p, nil
	}
	return nil, fmt.Errorf("no package %q", path)
}

// compile checks the code as the compiler does.
func compile(t testing.TB, source []byte) *types.Package {
	t.Helper()
	set := token.NewFileSet()
	f, err := parser.ParseFile(set, "plc.go", source, parser.ParseComments)
	if err != nil {
		t.Fatalf("%v in\n%s", err, source)
	}
	if !ast.IsGenerated(f) {
		t.Error("tools do not see that the code is generated")
	}
	c := types.Config{Importer: importer{}}
	p, err := c.Check("plc", set, []*ast.File{f}, nil)
	if err != nil {
		t.Fatalf("%v in\n%s", err, source)
	}
	return p
}

func number(name, typ string, id, size, at uint32, d ...adscodec.Dimension) adscodec.DataType {
	return adscodec.DataType{Name: name, Type: typ, DataType: id, Size: size, Offset: at, Dimensions: d}
}

func file(types []adscodec.DataType, symbols ...adscodec.Symbol) *tmc.File {
	return &tmc.File{Types: types, Modules: []tmc.Module{{Symbols: symbols}}}
}

func enumOf(name string, values ...adscodec.EnumValue) adscodec.DataType {
	return adscodec.DataType{Name: name, Type: "INT", DataType: 2, Size: 2, Enum: values}
}

func generate(t testing.TB, f *tmc.File, o Options) (*Code, string) {
	t.Helper()
	c, err := Generate(f, o)
	if err != nil {
		t.Fatal(err)
	}
	compile(t, c.Source)
	return c, strings.Join(strings.Fields(string(c.Source)), " ")
}

func TestGenerate(t *testing.T) {
	table := []adscodec.DataType{
		enumOf("E_State", adscodec.EnumValue{Name: "Off", Value: int64(0)}, adscodec.EnumValue{Name: "On", Value: int64(1)}, adscodec.EnumValue{Name: "Also", Value: int64(1)}, adscodec.EnumValue{Name: "Bad", Value: int64(-1)}),
		{Name: "Alias", Type: "E_State", DataType: 2, Size: 2},
		{Name: "ST_Motor", DataType: 65, Size: 24, Members: []adscodec.DataType{number("fSpeed", "LREAL", 5, 8, 0), number("eState", "E_State", 2, 2, 8), number("sName", "STRING(3)", 30, 4, 10), number("list", "INT", 2, 8, 14, adscodec.Dimension{Lower: 1, Length: 2}, adscodec.Dimension{Lower: 0, Length: 2}), number("tail", "INT", 2, 2, 22)}},
		{Name: "U", DataType: 65, Size: 2, Members: []adscodec.DataType{number("a", "INT", 2, 2, 0), number("b", "UINT", 18, 2, 0)}},
		{Name: "Holder", DataType: 65, Size: 4, Members: []adscodec.DataType{number("u", "U", 65, 2, 0), number("n", "INT", 2, 2, 2)}},
		{Name: "Part", DataType: 65, Size: 6, Members: []adscodec.DataType{number("n", "INT", 2, 2, 0), number("gone", "Nowhere", 65, 3, 2), {Name: "st", Type: "INT", DataType: 2, Size: 2, Flags: adscodec.TypeFlagStatic}}},
		{Name: "Nothing", DataType: 65, Size: 3, Members: []adscodec.DataType{number("gone", "Nowhere", 65, 3, 0)}},
		{Name: "Empty", Type: "INT", DataType: 2, Size: 4, Dimensions: []adscodec.Dimension{{}}}, {Name: "Raws", Type: "Nothing", DataType: 65, Size: 6, Dimensions: []adscodec.Dimension{{Length: 2}}},
	}
	f := file(table,
		adscodec.Symbol{Name: "Main.motor", Type: "ST_Motor", DataType: 65, Size: 24}, adscodec.Symbol{Name: "Main.state", Type: "Alias", DataType: 2, Size: 2},
		adscodec.Symbol{Name: "Main.u", Type: "U", DataType: 65, Size: 2}, adscodec.Symbol{Name: "Main.holder", Type: "Holder", DataType: 65, Size: 4}, adscodec.Symbol{Name: "Main.part", Type: "Part", DataType: 65, Size: 6},
		adscodec.Symbol{Name: "Main.nothing", Type: "Nothing", DataType: 65, Size: 3}, adscodec.Symbol{Name: "Main.unsized", Type: "INT", DataType: 2}, adscodec.Symbol{Name: "Main.none", Type: "Raw", DataType: 65, Size: 5}, adscodec.Symbol{Name: "Main.empty", Type: "Empty", DataType: 2, Size: 4}, adscodec.Symbol{Name: "Main.raws", Type: "Raws", DataType: 65, Size: 6},
		adscodec.Symbol{Name: "Main.p", Type: "POINTER TO INT", DataType: 65, Size: 8}, adscodec.Symbol{Name: "Main.wait", Type: "TIME", DataType: 19, Size: 4}, adscodec.Symbol{Name: "main.WAIT", Type: "TIME", DataType: 19, Size: 4},
	)
	c, text := generate(t, f, Options{})
	for _, want := range []string{
		"package plc", `import ( "fmt" "time" "github.com/otfabric/go-ads/client" )`,
		`MainMotor = client.NewSymbol[STMotor]("Main.motor", "STRUCT")`, `MainState = client.NewSymbol[EState]("Main.state", "")`, `return "ENUM INT (Bad=-1, Off=0, Also=1, On=1)"`,
		`MainU = client.NewReadOnlySymbol[U]("Main.u", "UNION")`, `MainHolder = client.NewReadOnlySymbol[Holder]`, `MainP = client.NewReadOnlySymbol[uint64]("Main.p", "POINTER")`, `[time.Duration]("Main.wait", "TIME")`,
		"type EState int16", "EStateBad EState = -1", `return "Off"`, `return fmt.Sprintf("EState(%d)", int16(v))`,
		"FSpeed float64 `ads:\"fSpeed,type=LREAL\"`", "EState EState `ads:\"eState\"`", "SName string `ads:\"sName,type=STRING(3)\"`", "List [2][2]int16 `ads:\"list,type=ARRAY [1..2, 0..1] OF INT\"`",
		"// STMotor is ST_Motor. type STMotor struct { FSpeed", "// Holder is Holder. It can be read and not written. type Holder struct { _ struct{} `ads:\",partial\"`", "type Part struct { _ struct{} `ads:\",partial\"` N int16",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the code has no %s", want)
		}
	}
	if strings.Contains(text, "St int16") || strings.Contains(text, "Nothing") {
		t.Error("the code has a member that is not in the bytes, or a type without a member")
	}
	var omitted []string
	for _, o := range c.Omitted {
		omitted = append(omitted, o.Name)
		if o.Err == nil {
			t.Errorf("%s: no reason", o.Name)
		}
	}
	if want := []string{"Main.empty", "Main.none", "Main.nothing", "Main.raws", "Main.unsized", "Nothing.gone", "Part.gone"}; !slices.Equal(omitted, want) {
		t.Errorf("left out %q, want %q", omitted, want)
	}
	if len(c.Symbols) != 7 || c.Symbols[1] != (Symbol{"Main.motor", "MainMotor", false}) || !c.Symbols[0].ReadOnly {
		t.Errorf("%+v", c.Symbols)
	}

	// Go copies arrays, so a large one is a slice.
	large := file(nil, adscodec.Symbol{Name: "a", Type: "ARRAY [0..32767] OF INT", DataType: 2, Size: 1 << 16}, adscodec.Symbol{Name: "b", Type: "ARRAY [0..32768] OF INT", DataType: 2, Size: 1<<16 + 2})
	large.Types = []adscodec.DataType{{Name: "ARRAY [0..32767] OF INT", Type: "INT", DataType: 2, Size: 1 << 16, Dimensions: []adscodec.Dimension{{Length: 32768}}}, {Name: "ARRAY [0..32768] OF INT", Type: "INT", DataType: 2, Size: 1<<16 + 2, Dimensions: []adscodec.Dimension{{Length: 32769}}}}
	if _, text := generate(t, large, Options{}); !strings.Contains(text, "[[32768]int16]") || !strings.Contains(text, "[[]int16]") {
		t.Error(text)
	}
	// Nothing to import, and no list of nothing.
	if _, text := generate(t, file(nil), Options{Package: "empty"}); !strings.HasSuffix(text, "package empty") {
		t.Error(text)
	}
	// The symbols of two modules, and two files in another order, are the same code.
	slices.Reverse(f.Types)
	slices.Reverse(f.Modules[0].Symbols)
	f.Modules = append(f.Modules, tmc.Module{Symbols: f.Modules[0].Symbols[5:]})
	f.Modules[0].Symbols = f.Modules[0].Symbols[:5]
	if again, err := Generate(f, Options{}); err != nil || string(again.Source) != string(c.Source) {
		t.Errorf("another order gives other code: %v", err)
	}
}

func TestSymbolsAndTheirTypes(t *testing.T) {
	inner := adscodec.DataType{Name: "Inner", DataType: 65, Size: 2, Members: []adscodec.DataType{number("x", "INT", 2, 2, 0)}}
	outer := adscodec.DataType{Name: "Outer", DataType: 65, Size: 4, Members: []adscodec.DataType{number("in", "Inner", 65, 2, 0), number("n", "INT", 2, 2, 2)}}
	other := adscodec.DataType{Name: "Other", DataType: 65, Size: 2, Members: []adscodec.DataType{number("y", "INT", 2, 2, 0)}}
	f := file([]adscodec.DataType{inner, outer, other}, adscodec.Symbol{Name: "Main.o", Type: "Outer", DataType: 65, Size: 4}, adscodec.Symbol{Name: "Main.z", Type: "Other", DataType: 65, Size: 2})
	for pattern, want := range map[string]string{"main.o": "MainO|Inner|Outer", "Main.o.in": "MainOIn|Inner", "**.x": "MainOInX|", "Main.*": "MainO|MainZ|Inner|Other|Outer"} {
		c, _ := generate(t, f, Options{Symbols: []string{pattern}})
		p := compile(t, c.Source)
		for _, name := range strings.Split(strings.Trim(want, "|"), "|") {
			if p.Scope().Lookup(name) == nil {
				t.Errorf("%s: no %s", pattern, name)
			}
		}
		if n := len(p.Scope().Names()); n != len(strings.Split(strings.Trim(want, "|"), "|")) {
			t.Errorf("%s: %q, want %s", pattern, p.Scope().Names(), want)
		}
	}
	c, _ := generate(t, f, Options{Symbols: []string{"Main.o", "MAIN.O", "Main.z"}})
	if len(c.Symbols) != 2 {
		t.Errorf("%+v", c.Symbols)
	}
}

func TestNames(t *testing.T) {
	for plc, want := range map[string]string{
		"ST_Motor": "STMotor", "bEnabled": "BEnabled", "Main.motor.speed": "MainMotorSpeed", "a1_2": "A1_2", "a1_b2": "A1B2", "motors[1].on": "Motors1On", "grid[1,2]": "Grid1_2", "grid[-1]": "Grid1",
		"_bOn": "XBOn", "__x": "XX", "1st": "X1st", "": "X", "_": "X", "速度": "X速度", "größe": "Größe", "éa": "Éa", "Tc2_System.E_X": "Tc2SystemEX", "a\xffb": "AB",
	} {
		got := goName(plc)
		if got != want || !token.IsIdentifier(got) || !token.IsExported(got) {
			t.Errorf("%q is %q, want %q", plc, got, want)
		}
	}
	if got := quoted("a\nfunc init() {}"); strings.Contains(got, "\n") {
		t.Errorf("%q", got)
	}
	if got := quoted(strings.Repeat("ä", 500)); len(got) > 210 {
		t.Errorf("%d bytes", len(got))
	}
}

func TestSameNames(t *testing.T) {
	motor := func(members ...string) adscodec.DataType {
		d := adscodec.DataType{Name: "ST_Motor", DataType: 65, Size: uint32(2 * len(members))}
		for i, m := range members {
			d.Members = append(d.Members, number(m, "INT", 2, 2, uint32(2*i)))
		}
		return d
	}
	variable := func(name, typ string, size uint32) adscodec.Symbol {
		return adscodec.Symbol{Name: name, Type: typ, DataType: 2, Size: size}
	}
	for name, c := range map[string]struct {
		file   *tmc.File
		names  [2]string // that are the same
		rename map[string]string
	}{
		"symbols":          {file(nil, variable("a.b", "INT", 2), variable("a_b", "INT", 2)), [2]string{"a.b", "a_b"}, map[string]string{"A_B": "Other"}},
		"members":          {file([]adscodec.DataType{motor("a_b", "ab_", "aB")}, variable("m", "ST_Motor", 6)), [2]string{"ST_Motor.a_b", "ST_Motor.aB"}, map[string]string{"st_motor.aB": "Other"}},
		"types":            {file([]adscodec.DataType{motor("x"), enumOf("STMotor", adscodec.EnumValue{Name: "On", Value: int64(1)})}, variable("m", "ST_Motor", 2), variable("n", "STMotor", 2)), [2]string{"ST_Motor", "STMotor"}, map[string]string{"ST_Motor": "Motor"}},
		"types, other way": {file([]adscodec.DataType{motor("x"), enumOf("STMotor", adscodec.EnumValue{Name: "On", Value: int64(1)})}, variable("m", "STMotor", 2), variable("n", "ST_Motor", 2)), [2]string{"STMotor", "ST_Motor"}, map[string]string{"ST_Motor": "Motor"}},
		"values":           {file([]adscodec.DataType{enumOf("E", adscodec.EnumValue{Name: "a_b", Value: int64(1)}, adscodec.EnumValue{Name: "aB", Value: int64(2)})}, variable("m", "E", 2)), [2]string{"E.a_b", "E.aB"}, map[string]string{"E.aB": "EOther"}},
		"value inside":     {file([]adscodec.DataType{enumOf("E", adscodec.EnumValue{Name: "a_b", Value: int64(1)}, adscodec.EnumValue{Name: "aB", Value: int64(2)}), {Name: "S", DataType: 65, Size: 4, Members: []adscodec.DataType{number("list", "E", 2, 4, 0, adscodec.Dimension{Length: 2})}}}, variable("m", "S", 4)), [2]string{"E.a_b", "E.aB"}, map[string]string{"E.aB": "EOther"}},
		"value and symbol": {file([]adscodec.DataType{enumOf("E", adscodec.EnumValue{Name: "a", Value: int64(1)})}, variable("m", "E", 2), variable("z", "E", 2), variable("EA", "INT", 2)), [2]string{"E.a", "EA"}, map[string]string{"EA": "Other"}},
	} {
		_, err := Generate(c.file, Options{})
		if !errors.Is(err, ErrName) || !strings.Contains(err.Error(), c.names[0]) || !strings.Contains(err.Error(), c.names[1]) {
			t.Errorf("%s: %v", name, err)
		}
		if got, _ := generate(t, c.file, Options{Rename: c.rename}); !strings.Contains(string(got.Source), slices.Collect(func(yield func(string) bool) {
			for _, to := range c.rename {
				yield(to)
			}
		})[0]) {
			t.Errorf("%s: not renamed", name)
		}
	}
}

func TestOptions(t *testing.T) {
	f := file(nil, adscodec.Symbol{Name: "Main.x", Type: "INT", DataType: 2, Size: 2})
	for name, c := range map[string]struct {
		o    Options
		want error
	}{
		"package":         {Options{Package: "my-plc"}, ErrName},
		"blank package":   {Options{Package: "_"}, ErrName},
		"keyword":         {Options{Package: "func"}, ErrName},
		"no name":         {Options{Rename: map[string]string{"Main.x": "a b"}}, ErrName},
		"not exported":    {Options{Rename: map[string]string{"Main.x": "speed"}}, ErrName},
		"not there":       {Options{Rename: map[string]string{"Main.y": "Y"}}, ErrName},
		"twice":           {Options{Rename: map[string]string{"Main.x": "X", "MAIN.X": "Y"}}, ErrName},
		"pattern":         {Options{Symbols: []string{"Main.x", "Main.y"}}, ErrPattern},
		"no such pattern": {Options{Symbols: []string{"[["}}, nil},
		"size":            {Options{Size: 10}, ErrLimit},
	} {
		if got, err := Generate(f, c.o); err == nil || got != nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	loop := file([]adscodec.DataType{{Name: "A", Type: "B", Size: 2}, {Name: "B", Type: "A", Size: 2}})
	if _, err := Generate(loop, Options{}); !errors.Is(err, adscodec.ErrMalformed) {
		t.Errorf("types in a circle: %v", err)
	}
}

// everything has each kind of code.
func everything() *tmc.File {
	return file([]adscodec.DataType{
		enumOf("E", adscodec.EnumValue{Name: "On", Value: int64(1)}, adscodec.EnumValue{Name: "Off", Value: int64(2)}),
		{Name: "S", DataType: 65, Size: 10, Members: []adscodec.DataType{number("e", "E", 2, 2, 0), number("list", "INT", 2, 4, 2, adscodec.Dimension{Length: 2}), number("gone", "Nowhere", 65, 3, 6)}},
		{Name: "T", DataType: 65, Size: 2, Members: []adscodec.DataType{number("wait", "INT", 2, 2, 0)}},
	}, adscodec.Symbol{Name: "Main.s", Type: "S", DataType: 65, Size: 10}, adscodec.Symbol{Name: "Main.t", Type: "T", DataType: 65, Size: 2}, adscodec.Symbol{Name: "Main.gone", Type: "Nowhere", DataType: 65, Size: 3})
}

// Every limit from nothing to enough gives an error or all of the code.
func TestSize(t *testing.T) {
	want, _ := generate(t, everything(), Options{})
	enough := 0
	for size := 1; enough == 0; size++ {
		got, err := Generate(everything(), Options{Size: size})
		switch {
		case err == nil && string(got.Source) != string(want.Source), err != nil && !errors.Is(err, ErrLimit):
			t.Fatalf("within %d bytes: %v", size, err)
		case err == nil:
			enough = size
		}
	}
	if enough < len(want.Source) || enough > 2*len(want.Source) {
		t.Errorf("%d bytes of code needed a limit of %d", len(want.Source), enough)
	}
}

// A small file can name very many parts. What does not fit is refused before it is made.
func TestSizeOfManyParts(t *testing.T) {
	f := file([]adscodec.DataType{{Name: "S", DataType: 65, Size: 2, Members: []adscodec.DataType{number("x", "INT", 2, 2, 0)}}, {Name: "A", Type: "S", DataType: 65, Size: 2 << 19, Dimensions: []adscodec.Dimension{{Length: 1 << 19}}}},
		adscodec.Symbol{Name: "Main.a", Type: "A", DataType: 65, Size: 2 << 19})
	took := measure.Sum(func() any {
		_, err := Generate(f, Options{Symbols: []string{"Main.a[*].x"}, Size: 1 << 20})
		if !errors.Is(err, ErrLimit) {
			t.Error(err)
		}
		return nil
	})
	f.Types[1].Size, f.Types[1].Dimensions = 4<<20, []adscodec.Dimension{{Length: 2 << 20}}
	f.Modules[0].Symbols[0].Size = 4 << 20
	if _, err := Generate(f, Options{Symbols: []string{"Main.a[*].y"}}); !errors.Is(err, adscodec.ErrTypeLimit) {
		t.Errorf("a pattern that has to look at two million parts: %v", err)
	}
	if took.Allocated > 100<<20 {
		t.Errorf("%d bytes allocated for a limit of 1 MiB", took.Allocated)
	}
}

// A mistake of the generator is an error, and no file that does not compile.
func TestNoGo(t *testing.T) {
	g := &generator{done: map[string]*goType{"X": {name: "X", source: "type X struct {"}}}
	if got, err := g.source(Options{Package: "plc", Size: 1 << 20}, ""); err == nil || got != nil {
		t.Errorf("%s, %v", got, err)
	}
}

func TestArrayWithoutElements(t *testing.T) {
	code, _ := generate(t, file([]adscodec.DataType{{Name: "None", Type: "INT", DataType: 2, Dimensions: []adscodec.Dimension{{}}}}, adscodec.Symbol{Name: "Main.x", Type: "None", DataType: 2, Size: 2}), Options{})
	if len(code.Omitted) != 1 || !strings.Contains(fmt.Sprint(code.Omitted), "without elements") {
		t.Errorf("%+v", code.Omitted)
	}
}

// Names of a file end up in names, strings, tags and comments of the code.
func FuzzGenerate(f *testing.F) {
	for _, name := range []string{"bOn", "a`b", "a\"b\\", "a\n}\nfunc init() { panic(1) }", "a*/b", "a,b", "-", "速度", "\u2028", "", "String", "ADSType", "_", "a.b[1]"} {
		f.Add(name, "ST_Motor", "Off", name)
		f.Add("x", name, name, "Main.x")
	}
	f.Fuzz(func(t *testing.T, member, typ, value, symbol string) {
		file := file([]adscodec.DataType{
			{Name: typ, DataType: 65, Size: 6, Members: []adscodec.DataType{number(member, "INT", 2, 2, 0), number("second", "E", 2, 2, 2), number("third", "Range", 2, 2, 4)}},
			enumOf("E", adscodec.EnumValue{Name: value, Value: int64(0)}, adscodec.EnumValue{Name: "other", Value: int64(1)}),
			{Name: "Range", Type: "INT (0..GVL." + value + ")", DataType: 2, Size: 2}, {Name: "INT (0..GVL." + value + ")", Type: "INT", DataType: 2, Size: 2},
		}, adscodec.Symbol{Name: symbol, Type: typ, DataType: 65, Size: 6})
		c, err := Generate(file, Options{})
		if err != nil {
			return
		}
		p := compile(t, c.Source)
		for _, name := range p.Scope().Names() {
			if !token.IsExported(name) {
				t.Errorf("the code has %s", name)
			}
		}
	})
}
