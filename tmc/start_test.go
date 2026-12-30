// SPDX-License-Identifier: MIT

package tmc

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/internal/measure"
)

// startOf returns the start values as Go values, and what was not used, as text.
func startOf(t *testing.T, f *File, types *adscodec.Types) (map[string]any, []string) {
	t.Helper()
	list, unused, err := f.StartValues(0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	for _, v := range list {
		s := symbol(t, f, v.Name)
		if len(v.Data) != int(s.Size) {
			t.Errorf("%s: %d bytes of %d", v.Name, len(v.Data), s.Size)
		}
		if s.Type == "BIT" {
			out[v.Name] = v.Data[0] == 1
			continue
		}
		if out[v.Name], err = types.DecodeSymbol(s, v.Data); err != nil && !errors.Is(err, adscodec.ErrUnsupportedType) && !errors.Is(err, adscodec.ErrMalformed) {
			t.Error(err)
		}
	}
	var not []string
	for _, u := range unused {
		why := "?"
		for name, err := range map[string]error{"form": ErrStartForm, "place": ErrStartPlace, "value": ErrStartValue} {
			if errors.Is(u.Err, err) {
				why = name
			}
		}
		not = append(not, fmt.Sprintf("%s=%s: %s", u.Name, u.Text, why))
	}
	return out, not
}

// The start values that the PLC sources of the two projects of Beckhoff declare, at the
// commits in testdata/README.md: MAIN.TcPOU, GVL.TcGVL, TComplexStruct.TcDUT and
// TSimpleStruct.TcDUT. The source has DT#1993-06-12-15:36:55.40, and a DT whole seconds.
func TestStartOfRealFiles(t *testing.T) {
	for file, want := range map[string]map[string]any{
		"beckhoff_dotnet-sample.tmc": {
			"MAIN.text": "Hello TwinCAT", "MAIN.Time1": 21*time.Hour + 33*time.Minute + 23*time.Second + 231*time.Millisecond,
			"MAIN.Date1": time.Date(1993, 6, 12, 15, 36, 55, 0, time.UTC), "MAIN.bool1": false, "MAIN.int1": int16(30000), "MAIN.dint1": int32(125000),
			"MAIN.usint1": uint8(200), "MAIN.real1": float64(float32(1.2)), "MAIN.lreal1": 3.5, "MAIN.str1": "this is a test string", "MAIN.str2": "hallo",
			"MAIN.uintValue": uint32(54321), "MAIN.boolValue": true, "MAIN.dintValue": int32(-12345678),
			"MAIN.complexStruct1": map[string]any{"intVal": int16(1200), "dintArr": []any{int32(0), int32(0), int32(0), int32(0)}, "boolVal": false, "byteVal": uint8(10), "stringVal": "hallo",
				"simpleStruct1": map[string]any{"lrealVal": 1.23, "dintVal1": int32(120000)}},
		},
		"beckhoff_java-sample.tmc": {
			"GVL.PLCVarUDINT": uint32(1234), "GVL.PLCVarUDINTArray": []any{uint32(5), uint32(4), uint32(3), uint32(2), uint32(1), uint32(0)},
			"MAIN.uintValue": uint16(54321), "MAIN.boolValue": true, "MAIN.dintValue": int32(-12345678),
		},
	} {
		f, types := parseFile(t, file)
		got, unused := startOf(t, f, types)
		if len(unused) > 0 {
			t.Errorf("%s: not used: %q", file, unused)
		}
		for name, v := range want {
			if fmt.Sprint(got[name]) != fmt.Sprint(v) {
				t.Errorf("%s: %s is %v, want %v", file, name, got[name], v)
			}
		}
		// Every other symbol of these programs has none; TwinCAT makes the rest.
		for name := range got {
			if _, ok := want[name]; !ok && (strings.HasPrefix(name, "MAIN.") || strings.HasPrefix(name, "GVL.")) {
				t.Errorf("%s: %s has a start value: %v", file, name, got[name])
			}
		}
	}
	f, types := parseFile(t, "plc-design-patterns_strategy.tmc")
	if got, unused := startOf(t, f, types); len(got) != 14 || len(unused) != 0 {
		t.Errorf("%d start values, not used %q", len(got), unused)
	}
}

func item(name, typ string, bits, at int, start string) string {
	return fmt.Sprintf("<SubItem><Name>%s</Name><Type>%s</Type><BitSize>%d</BitSize><BitOffs>%d</BitOffs>%s</SubItem>", name, typ, bits, at, start)
}

func val(text string) string { return "<Default><Value>" + text + "</Value></Default>" }

func part(name, value string) string {
	return "<SubItem><Name>" + name + "</Name>" + value + "</SubItem>"
}

func program(symbols ...string) string {
	return `<Module><DataAreas><DataArea><AreaNo CreateSymbols="1"/>` + strings.Join(symbols, "") + "</DataArea></DataAreas></Module>"
}

func variable[N int | int64](name, typ string, bits N, rest string) string {
	return fmt.Sprintf("<Symbol><Name>%s</Name><BitSize>%d</BitSize><BaseType>%s</BaseType>%s</Symbol>", name, bits, typ, rest)
}

const twoOf = "<ArrayInfo><LBound>1</LBound><Elements>2</Elements></ArrayInfo>"

// started has a start value at each level: Level has one as a type, Inner as members, Outer
// one for a member of Inner, and Derived has those of what it extends.
func started() []byte {
	return doc(
		"<DataType><Name>Level</Name><BitSize>16</BitSize><BaseType>INT</BaseType>"+val("7")+"</DataType>"+
			"<DataType><Name>Inner</Name><BitSize>64</BitSize>"+item("a", "INT", 16, 0, val("1"))+item("b", "Level", 16, 16, "")+item("c", "Level", 16, 32, val("3"))+item("x", "BIT", 1, 48, "")+item("y", "BIT", 1, 49, "<Default><Bool>true</Bool></Default>")+"</DataType>"+
			"<DataType><Name>Outer</Name><BitSize>128</BitSize>"+item("one", "Inner", 64, 0, "<Default>"+part(".a", "<Value>10</Value>")+"</Default>")+item("two", "Inner", 64, 64, "")+"</DataType>"+
			"<DataType><Name>Derived</Name><BitSize>144</BitSize><ExtendsType>Outer</ExtendsType>"+item("more", "INT", 16, 128, val("9"))+"</DataType>",
		program(
			variable("M.plain", "INT", 16, ""), variable("M.level", "Level", 16, ""), variable("M.own", "Level", 16, val("8")),
			variable("M.derived", "Derived", 144, "<Default>"+part(".two.a", "<Value>20</Value>")+part(".one.X", "<Bool>true</Bool>")+part(".one.y", "<Value>0</Value>")+"</Default>"),
			variable("M.list", "Inner", 128, twoOf+"<Default>"+part("[2].b", "<Value>5</Value>")+"</Default>"),
			variable("M.levels", "Level", 32, twoOf),
		))
}

// That of the symbol counts first, then that of the member where it is declared, and then
// that of the type, for each part on its own.
func TestStartPrecedence(t *testing.T) {
	inner := func(a, b, c int16, x, y bool) map[string]any {
		return map[string]any{"a": a, "b": b, "c": c, "x": x, "y": y}
	}
	f, types := parse(t, started(), Options{})
	got, unused := startOf(t, f, types)
	want := map[string]any{
		"M.level": int16(7), "M.own": int16(8), "M.levels": []any{int16(7), int16(7)},
		"M.derived": map[string]any{"one": inner(10, 7, 3, true, false), "two": inner(20, 7, 3, false, true), "more": int16(9)},
		"M.list":    []any{inner(1, 7, 3, false, true), inner(1, 5, 3, false, true)},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) || len(unused) > 0 {
		t.Errorf("got  %v\nwant %v\nnot used %q", got, want, unused)
	}
	// Changing what was returned changes nothing for the next caller.
	list, _, _ := f.StartValues(0)
	for _, v := range list {
		clear(v.Data)
	}
	if again, _ := startOf(t, f, types); fmt.Sprint(again) != fmt.Sprint(want) {
		t.Errorf("after a change: %v", again)
	}
}

// Nothing is zero without a word when the file says something else.
func TestStartNotUsed(t *testing.T) {
	types := "<DataType><Name>S</Name><BitSize>48</BitSize>" + item("a", "INT", 16, 0, val("70000")) + item("bits", "BIT", 2, 16, val("1")) + item("p", "INT", 32, 32, "") + "</DataType>" +
		colors
	pointer := `<Symbol><Name>M.p</Name><BitSize>32</BitSize><BaseType PointerTo="1">INT</BaseType>` + val("4") + "</Symbol>"
	f, table := parse(t, doc(types, program(
		variable("M.s", "S", 48, "<Default>"+part(".none", "<Value>1</Value>")+part("nothing", "<Value>1</Value>")+part("[0]", "<Value>1</Value>")+part(".a.b", "<Value>1</Value>")+part("", "<Value>1</Value>")+part(".a", "<Other>1</Other>")+"</Default>"),
		variable("M.list", "INT", 32, twoOf+"<Default>"+part("[0]", "<Value>1</Value>")+part("[3]", "<Value>1</Value>")+part("[1,1]", "<Value>1</Value>")+part("[1", "<Value>1</Value>")+part("[2]", "<Value>6</Value>")+"</Default>"),
		variable("M.odd", "INT", 16, "<Default><Other>5</Other></Default>"),
		variable("M.both", "INT", 16, "<Default><Value>5</Value><Bool>true</Bool></Default>"),
		variable("M.mixed", "S", 48, "<Default><Value>5</Value>"+part(".a", "<Value>1</Value>")+"</Default>"),
		variable("M.whole", "S", 48, val("5")),
		variable("M.text", "INT", 16, "<Default><String>5</String></Default>"),
		variable("M.word", "INT", 16, val("five")),
		variable("M.minus", "UINT", 16, val("-1")),
		variable("M.bool", "BOOL", 8, val("2")),
		variable("M.long", "STRING(3)", 32, "<Default><String>four</String></Default>"),
		variable("M.commas", "LREAL", 64, val("1,234,5")),
		variable("M.mix", "LREAL", 64, val("1.234,5")),
		variable("M.inf", "LREAL", 64, val("inf")),
		variable("M.hex", "LREAL", 64, val("0x1p4")),
		variable("M.big", "REAL", 32, val("1e39")),
		variable("M.t1", "TIME", 32, at("T#1.2.3S")), variable("M.t2", "TIME", 32, at("T#1S1M")), variable("M.t3", "TIME", 32, at("T#0.1MS")), variable("M.t4", "TIME", 32, at("T#")),
		variable("M.t5", "TIME", 32, at("X#1S")), variable("M.t6", "TIME_OF_DAY", 32, at("TOD#1:2")), variable("M.t7", "TIME", 32, at("T#-1S")), variable("M.t8", "LTIME", 64, at("LTIME#9999999999D")),
		variable("M.t9", "LTIME", 64, at("LTIME#1.5NS")), variable("M.t10", "TIME", 32, at("soon")), variable("M.t11", "TIME", 32, at("T#1.5S20MS")), variable("M.t12", "INT", 16, at("T#1S")),
		variable("M.e1", "INT", 16, "<Default><EnumText>Color.Blue</EnumText></Default>"), variable("M.e2", "Color", 16, "<Default><EnumText>Black</EnumText></Default>"), variable("M.e3", "SINT", 8, "<Default><EnumText>Color.Red</EnumText></Default>"),
		variable("M.pointer", "PVOID", 32, val("5")), variable("M.e4", "INT", 16, "<Default><EnumText>Nowhere.Red</EnumText></Default>"),
		variable("M.id", "GUID", 128, "<Default>"+part(".Data4[8]", "<Value>1</Value>")+part(".Data5", "<Value>1</Value>")+"</Default>"),
		variable("M.point", "REAL", 32, val(" 2.5 ")),
		pointer,
		"<Symbol><Name>M.empty</Name><BaseType>INT</BaseType>"+val("5")+"</Symbol>",
	)), Options{})
	got, unused := startOf(t, f, table)
	slices.Sort(unused)
	want := []string{
		"M.big=1e39: value", "M.bool=2: value", "M.both=: form", "M.commas=1,234,5: value", "M.empty=5: place", "M.hex=0x1p4: value", "M.inf=inf: value",
		"M.list[0]=1: place", "M.list[1,1]=1: place", "M.list[1=1: place", "M.list[3]=1: place", "M.long=four: value", "M.minus=-1: value", "M.mix=1.234,5: value", "M.mixed=: form",
		"M.odd=: form", "M.p=4: value", "M.s.a.b=1: place", "M.s.a=: form", "M.s.none=1: place", "M.s=1: place", "M.s[0]=1: place", "M.s.nothing=1: place", "M.text=5: value", "M.whole=5: value", "M.word=five: value",
		"M.t1=T#1.2.3S: value", "M.t2=T#1S1M: value", "M.t3=T#0.1MS: value", "M.t4=T#: value", "M.t5=X#1S: value", "M.t6=TOD#1:2: value", "M.t7=T#-1S: value", "M.t8=LTIME#9999999999D: value",
		"M.t9=LTIME#1.5NS: value", "M.t10=soon: value", "M.t11=T#1.5S20MS: value", "M.t12=T#1S: value", "M.e1=Color.Blue: value", "M.e2=Black: value", "M.e3=Color.Red: value", "M.e4=Nowhere.Red: value", "M.pointer=5: value", "M.id.Data4[8]=1: place", "M.id.Data5=1: place",
		"S.a=70000: value", "S.bits=1: place",
	}
	slices.Sort(want)
	if !slices.Equal(unused, want) {
		t.Errorf("not used:\n%s\nwant\n%s", strings.Join(unused, "\n"), strings.Join(want, "\n"))
	}
	if fmt.Sprint(got["M.list"], got["M.point"]) != "[0 6] 2.5" {
		t.Errorf("%v", got)
	}
}

// Numbers of each kind, and the dimensions of an array.
func TestStartValuesByType(t *testing.T) {
	grid := "<ArrayInfo><LBound>0</LBound><Elements>2</Elements></ArrayInfo><ArrayInfo><LBound>-1</LBound><Elements>2</Elements></ArrayInfo>"
	f, types := parse(t, doc("<DataType><Name>State</Name><BitSize>16</BitSize><BaseType>INT</BaseType><EnumInfo><Text>Off</Text><Enum>0</Enum></EnumInfo><EnumInfo><Text>On</Text><Enum>4</Enum></EnumInfo></DataType>", program(
		variable("M.sint", "SINT", 8, val("-128")), variable("M.lint", "LINT", 64, val("-9223372036854775808")), variable("M.ulint", "ULINT", 64, val("18446744073709551615")),
		variable("M.byte", "BYTE", 8, val("255")), variable("M.real", "REAL", 32, val("-1,5E+3")), variable("M.wide", "WSTRING(5)", 96, "<Default><String> é </String></Default>"),
		variable("M.state", "State", 16, val("4")), variable("M.ltime", "LTIME", 64, val("1500")), variable("M.date", "DATE", 32, val("86400")),
		variable("M.grid", "INT", 64, grid+"<Default>"+part("[1,-1]", "<Value>3</Value>")+part("[0, 0]", "<Value>2</Value>")+"</Default>"),
	)), Options{})
	got, unused := startOf(t, f, types)
	want := map[string]any{
		"M.sint": int8(-128), "M.lint": int64(-1 << 63), "M.ulint": uint64(1<<64 - 1), "M.byte": uint8(255), "M.real": float32(-1500), "M.wide": " é ",
		"M.state": int16(4), "M.ltime": 1500 * time.Nanosecond, "M.date": time.Date(1970, 1, 2, 0, 0, 0, 0, time.UTC),
		"M.grid": []any{[]any{int16(0), int16(2)}, []any{int16(3), int16(0)}},
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if fmt.Sprint(got[name]) != fmt.Sprint(want[name]) {
			t.Errorf("%s: %#v, want %#v", name, got[name], want[name])
		}
	}
	if len(unused) > 0 {
		t.Errorf("not used: %q", unused)
	}
}

// A few bytes can declare arrays of gigabytes, and arrays in arrays.
func TestStartMemory(t *testing.T) {
	array := func(n int, bits int64) []byte {
		return doc("<DataType><Name>Level</Name><BitSize>8</BitSize><BaseType>SINT</BaseType>"+val("7")+"</DataType>",
			program(variable("M.a", "Level", bits, fmt.Sprintf("<ArrayInfo><LBound>0</LBound><Elements>%d</Elements></ArrayInfo>", n))))
	}
	// The type has 1 byte and the array n, which is made for the type and the symbol.
	const n = 1 << 20
	f, _ := parse(t, array(n, 8*n), Options{})
	took := measure.Sum(func() any {
		v, _, err := f.StartValues(2*n + 1)
		if err != nil || len(v) != 1 || v[0].Data[n-1] != 7 {
			t.Errorf("at the limit: %v", err)
		}
		return v
	})
	if took.Allocated > 2*n+64<<10 {
		t.Errorf("%d bytes allocated for a limit of %d", took.Allocated, 2*n+1)
	}
	if _, _, err := f.StartValues(2 * n); !errors.Is(err, adscodec.ErrTypeLimit) {
		t.Errorf("one byte over: %v", err)
	}
	f, _ = parse(t, array(500<<20, 8*500<<20), Options{})
	took = measure.Sum(func() any {
		if _, _, err := f.StartValues(0); !errors.Is(err, adscodec.ErrTypeLimit) {
			t.Errorf("500 MiB: %v", err)
		}
		return nil
	})
	if took.Allocated > 1<<20 {
		t.Errorf("%d bytes allocated for a refusal", took.Allocated)
	}
	// Types that contain themselves have no values.
	loop, err := Parse(doc("<DataType><Name>A</Name><BitSize>16</BitSize><BaseType>B</BaseType></DataType><DataType><Name>B</Name><BitSize>16</BitSize><BaseType>A</BaseType></DataType>", ""), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := loop.StartValues(0); !errors.Is(err, adscodec.ErrMalformed) {
		t.Errorf("a circle: %v", err)
	}
}

// Each of many start values names a member of a structure with many: that is a look at a
// map, and no search through all of them.
func TestStartWork(t *testing.T) {
	file := func(n int) *File {
		var members, parts strings.Builder
		for i := range n {
			members.WriteString(item(fmt.Sprintf("m%d", i), "INT", 16, 16*i, ""))
			parts.WriteString(part(fmt.Sprintf(".m%d", i), "<Value>1</Value>"))
		}
		f, _ := parse(t, doc(fmt.Sprintf("<DataType><Name>S</Name><BitSize>%d</BitSize>%s</DataType>", 16*n, members.String()), program(variable("M.s", "S", 16*n, "<Default>"+parts.String()+"</Default>"))), Options{})
		return f
	}
	work := func(f *File) time.Duration {
		return measure.CPU(func() {
			if _, unused, err := f.StartValues(0); err != nil || len(unused) > 0 {
				t.Fatal(err, len(unused))
			}
		})
	}
	small, large := work(file(500)), work(file(16_000))
	if large > 32*8*small { // 32 times as many; a search makes it 1024 times the work
		t.Errorf("%v for 500 members, %v for 16,000", small, large)
	}
}

func TestMethods(t *testing.T) {
	f, types := parseFile(t, "beckhoff_dotnet-sample.tmc")
	m, err := types.Method("FB_Math", "addition")
	if err != nil {
		t.Fatal(err)
	}
	dint := func(name string, flag uint32) adscodec.Parameter {
		return adscodec.Parameter{Name: name, Type: "DINT", Size: 4, DataType: 3, Flags: flag}
	}
	want := adscodec.Method{Name: "Addition", VTableIndex: 4, Flags: adscodec.MethodFlagPLCCall, Parameters: []adscodec.Parameter{
		dint("a", adscodec.ParameterFlagIn), dint("b", adscodec.ParameterFlagIn), dint("sum", adscodec.ParameterFlagOut)}}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("%+v", m)
	}
	if _, err := types.MethodCodec(m); err != nil {
		t.Error(err)
	}
	// A function block whose bytes cannot be written as a whole says so now.
	if _, err := types.Encode("FB_Math", map[string]any{"calls": int16(1)}); !errors.Is(err, adscodec.ErrUnsupportedType) {
		t.Errorf("a function block: %v", err)
	}
	_ = f
	// The third file has only methods without RpcEnable: getters and setters.
	f, _ = parseFile(t, "plc-design-patterns_strategy.tmc")
	for _, e := range f.Types {
		if len(e.Methods) > 0 {
			t.Errorf("%s: %v", e.Name, e.Methods)
		}
	}
}

func TestMethodForms(t *testing.T) {
	method := func(enable, name, rest string) string {
		return `<Method><Name ` + enable + `>` + name + "</Name>" + rest + "</Method>"
	}
	in := func(typ, direction string) string {
		return `<Parameter><Name>p</Name><Type RpcDirection="` + direction + `">` + typ + "</Type><BitSize>16</BitSize></Parameter>"
	}
	f, types := parse(t, doc(
		"<DataType><Name>State</Name><BitSize>16</BitSize><BaseType>INT</BaseType></DataType>"+
			"<DataType><Name>Base</Name><BitSize>32</BitSize>"+
			method(`RpcEnable="plc" VTableIndex="#x10"`, "Start", "<Comment> c </Comment><ReturnType>State</ReturnType><ReturnBitSize>16</ReturnBitSize>"+in("State", "in"))+
			method(`RpcEnable="true"`, "Both", in("INT", "inout"))+method(`RpcEnable="false"`, "Off", "")+method("", "None", "")+method(`RpcEnable="0"`, "Zero", "")+
			"</DataType><DataType><Name>More</Name><BitSize>32</BitSize><ExtendsType>Base</ExtendsType>"+method(`RpcEnable="plc"`, "START", "")+"</DataType>"+
			"<DataType><Name>Same</Name><BitSize>32</BitSize><ExtendsType>Base</ExtendsType></DataType>", ""), Options{})
	names := map[string][]string{}
	for _, e := range f.Types {
		for _, m := range e.Methods {
			names[e.Name] = append(names[e.Name], m.Name)
		}
		if (e.Flags&adscodec.TypeFlagMethods != 0) != (len(e.Methods) > 0) {
			t.Errorf("%s: flags %#x", e.Name, e.Flags)
		}
	}
	if want := map[string][]string{"Base": {"Start", "Both"}, "More": {"Both", "START"}, "Same": {"Start", "Both"}}; !reflect.DeepEqual(names, want) {
		t.Errorf("%v", names)
	}
	m, err := types.Method("Same", "Start")
	if err != nil || m.VTableIndex != 16 || m.Comment != "c" || m.ReturnType != "State" || m.ReturnSize != 2 || m.ReturnDataType != 2 || m.Parameters[0].DataType != 2 {
		t.Errorf("%+v, %v", m, err)
	}
	if _, err := types.MethodCodec(m); err != nil {
		t.Error(err)
	}
	if m, err = types.Method("Base", "Both"); err != nil {
		t.Fatal(err)
	}
	if _, err := types.MethodCodec(m); err == nil {
		t.Error("a method with a parameter that goes both ways can be called")
	}
	for _, bad := range []string{
		method(`RpcEnable="plc" VTableIndex="-1"`, "m", ""), method(`RpcEnable="plc"`, strings.Repeat("m", maxName+1), ""),
		method(`RpcEnable="plc"`, "m", "<ReturnType>INT</ReturnType><ReturnBitSize>x</ReturnBitSize>"), method(`RpcEnable="plc"`, "m", "<ReturnType>"+strings.Repeat("m", maxName+1)+"</ReturnType>"),
		method(`RpcEnable="plc"`, "m", "<Parameter><Name>"+strings.Repeat("p", maxName+1)+"</Name></Parameter>"),
		method(`RpcEnable="plc"`, "m", "<Parameter><Name>p</Name><Type>INT</Type><BitSize>x</BitSize></Parameter>"),
	} {
		if _, err := Parse(doc("<DataType><Name>T</Name><BitSize>32</BitSize>"+bad+"</DataType>", ""), Options{}); !errors.Is(err, adscodec.ErrMalformed) && !errors.Is(err, adscodec.ErrTypeLimit) {
			t.Errorf("%.80s: %v", bad, err)
		}
	}
}

// everything is a file with each thing that takes memory.
func everything() []byte {
	return []byte(strings.Replace(string(started()), "</DataTypes>", `<DataType><Name>Base</Name><BitSize>32</BitSize><Method><Name RpcEnable="plc">Run</Name><Comment>c</Comment><ReturnType>INT</ReturnType><ReturnBitSize>16</ReturnBitSize>`+
		`<Parameter><Name>p</Name><Type RpcDirection="in">STRING(9)</Type><Comment>c</Comment><BitSize>80</BitSize><Properties><Property><Name>TcEncoding</Name><Value>UTF-8</Value></Property></Properties></Parameter></Method></DataType>`+
		`<DataType><Name>Same</Name><BitSize>32</BitSize><ExtendsType>Base</ExtendsType></DataType>`+
		`<DataType><Name>State</Name><BitSize>16</BitSize><BaseType>INT</BaseType><EnumInfo><Text>On</Text><Enum>1</Enum></EnumInfo></DataType></DataTypes>`, 1))
}

// Each limit from none to enough: too little is an error and never a part of the file.
func TestEachLimit(t *testing.T) {
	b := everything()
	f, made, err := read(b, Options{})
	if err != nil {
		t.Fatal(err)
	}
	step := 1
	if measure.Race {
		step = 17
	}
	for most := made; most >= 0; most -= step {
		if _, _, err := readWithin(b, Options{}, most); most < made != errors.Is(err, adscodec.ErrTypeLimit) || most == made && err != nil {
			t.Fatalf("a limit of %d where the file takes %d: %v", most, made, err)
		}
	}
	want, _, err := f.StartValues(0)
	if err != nil {
		t.Fatal(err)
	}
	enough := 0
	for memory := 1; enough == 0; memory++ {
		got, _, err := f.StartValues(memory)
		switch {
		case err == nil:
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("within %d bytes: %v", memory, got)
			}
			enough = memory
		case !errors.Is(err, adscodec.ErrTypeLimit) || got != nil:
			t.Fatalf("within %d bytes: %v, %v", memory, got, err)
		}
	}
	size := 0
	for _, v := range want {
		size += len(v.Data)
	}
	if enough < size || enough > 4*size {
		t.Errorf("%d bytes of values needed %d", size, enough)
	}
}

// Layouts that contradict themselves give no value in a wrong place.
func TestStartOddLayouts(t *testing.T) {
	array := func(n int) string {
		return fmt.Sprintf("<ArrayInfo><LBound>0</LBound><Elements>%d</Elements></ArrayInfo>", n)
	}
	f, types := parse(t, doc(
		"<DataType><Name>Level</Name><BitSize>16</BitSize><BaseType>INT</BaseType>"+val("7")+"</DataType>"+
			"<DataType><Name>S</Name><BitSize>16</BitSize>"+item("in", "Level", 16, 0, "")+item("behind", "INT", 16, 16, val("1"))+item("bit", "BIT", 1, 17, val("1"))+
			`<SubItem><Name Static="true">all</Name><Type>INT</Type><BitSize>16</BitSize>`+val("1")+"</SubItem></DataType>"+
			"<DataType><Name>Odd</Name><BitSize>40</BitSize><BaseType>Level</BaseType>"+array(2)+"</DataType><DataType><Name>None</Name><BitSize>16</BitSize><BaseType>Level</BaseType>"+array(0)+"</DataType>"+
			"<DataType><Name>Alias</Name><BitSize>16</BitSize><BaseType>Level</BaseType></DataType><DataType><Name>Unknown</Name><BitSize>16</BitSize></DataType>",
		program(variable("M.s", "S", 16, "<Default>"+part(".behind", "<Value>2</Value>")+"</Default>"), variable("M.alias", "Alias", 16, ""), variable("M.odd", "Odd", 40, ""), variable("M.none", "None", 16, ""), variable("M.wide", "Level", 32, ""), variable("M.short", "INT", 8, val("3")), variable("M.unknown", "Unknown", 16, val("3")), variable("M.unclear", "Nowhere", 16, val("3")))), Options{})
	got, unused := startOf(t, f, types)
	slices.Sort(unused)
	if want := []string{"M.s.behind=2: place", "M.short=3: value", "M.unclear=3: value", "M.unknown=3: value", "S.all=1: place", "S.behind=1: place", "S.bit=1: place"}; !slices.Equal(unused, want) {
		t.Errorf("not used %q", unused)
	}
	if fmt.Sprint(got["M.alias"]) != "7" {
		t.Errorf("%v", got)
	}
	var chain strings.Builder
	for i := range 66 {
		fmt.Fprintf(&chain, "<DataType><Name>A%d</Name><BitSize>16</BitSize><BaseType>A%d</BaseType></DataType>", i, i+1)
	}
	deep, err := Parse(doc(chain.String(), program(variable("M.deep", "A0", 16, ""))), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := deep.StartValues(0); !errors.Is(err, adscodec.ErrTypeLimit) {
		t.Errorf("a chain of %d types: %v", 66, err)
	}
}

const colors = `<DataType><Name Namespace="Lib">Color</Name><BitSize>16</BitSize><BaseType>INT</BaseType><EnumInfo><Text>Red</Text><Enum>300</Enum></EnumInfo><EnumInfo><Text>Green</Text><Enum>-2</Enum></EnumInfo></DataType>`

func at(text string) string { return "<Default><DateTime>" + text + "</DateTime></Default>" }

// The forms that other public projects have: times as literals, names of enumerations,
// also for a number, the parts of a GUID, and names of members without a point.
func TestStartForms(t *testing.T) {
	enum := func(text string) string { return "<Default><EnumText>" + text + "</EnumText></Default>" }
	f, types := parse(t, doc(colors+"<DataType><Name>Point</Name><BitSize>32</BitSize>"+item("x", "INT", 16, 0, "")+item("y", "INT", 16, 16, "")+"</DataType>", program(
		variable("M.number", "TIME", 32, at("5000")), variable("M.seconds", "TIME", 32, at("T#5S")), variable("M.half", "TIME", 32, at("T#0.5S")), variable("M.minutes", "TIME", 32, at("time#1h2m3s4ms")),
		variable("M.days", "TIME", 32, at("T#1D500MS")), variable("M.many", "TIME", 32, at("T#90M")), variable("M.none", "TIME", 32, at("T#0MS")), variable("M.long", "LTIME", 64, at("LTIME#1US2NS")),
		variable("M.clock", "TIME_OF_DAY", 32, at("TOD#4:15:0.25")), variable("M.count", "UDINT", 32, at("7")),
		variable("M.name", "Lib.Color", 16, enum("Green")), variable("M.qualified", "Lib.Color", 16, enum("Color.red")), variable("M.whole", "Lib.Color", 16, enum("Lib.Color.Red")), variable("M.other", "DINT", 32, enum("Lib.Color.Green")),
		variable("M.point", "Point", 32, "<Default>"+part("y", "<Value>3</Value>")+"</Default>"), variable("M.pointer", "PVOID", 32, val("0")),
		variable("M.id", "GUID", 128, "<Default>"+part(".Data1", "<Value>4294967295</Value>")+part(".Data2", "<Value>258</Value>")+part(".Data3", "<Value>772</Value>")+part(".Data4[0]", "<Value>5</Value>")+part(".Data4[7]", "<Value>6</Value>")+"</Default>"),
	)), Options{})
	list, unused, err := f.StartValues(0)
	if err != nil || len(unused) > 0 {
		t.Fatalf("not used %v, %v", unused, err)
	}
	raw := map[string][]byte{}
	got := map[string]string{}
	for _, v := range list {
		raw[v.Name] = v.Data
		if x, err := types.DecodeSymbol(symbol(t, f, v.Name), v.Data); err == nil {
			got[strings.TrimPrefix(v.Name, "M.")] = fmt.Sprint(x)
		}
	}
	for name, want := range map[string]string{
		"number": "5s", "seconds": "5s", "half": "500ms", "minutes": "1h2m3.004s", "days": "24h0m0.5s", "many": "1h30m0s", "none": "0s", "long": "1.002µs", "clock": "4h15m0.25s", "count": "7",
		"name": "-2", "qualified": "300", "whole": "300", "other": "-2", "point": "map[x:0 y:3]",
	} {
		if got[name] != want {
			t.Errorf("%s is %s, want %s", name, got[name], want)
		}
	}
	if want := []byte{255, 255, 255, 255, 2, 1, 4, 3, 5, 0, 0, 0, 0, 0, 0, 6}; !slices.Equal(raw["M.id"], want) {
		t.Errorf("GUID % x", raw["M.id"])
	}
	if !slices.Equal(raw["M.pointer"], make([]byte, 4)) {
		t.Errorf("pointer % x", raw["M.pointer"])
	}
}
