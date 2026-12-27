// SPDX-License-Identifier: MIT

package adscodec

import (
	"bytes"
	"errors"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
)

func param(name, typ string, id, size, flags uint32) Parameter {
	return Parameter{Name: name, Type: typ, DataType: id, Size: size, Flags: flags}
}

// golden returns the inputs and the result of each method, as an independent
// encoder gives them; see testdata/methods.
func golden(t *testing.T) map[string][2][]byte {
	t.Helper()
	b, err := os.ReadFile("testdata/methods/ads-interop_v0.10.0_calls.txt")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][2][]byte{}
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(strings.ReplaceAll(line, "-", ""))
		f = append(f, "", "") // methods without inputs or a result
		out[f[1]] = [2][]byte{unhex(t, f[2]), unhex(t, f[3])}
	}
	return out
}

func TestMethodCodec(t *testing.T) {
	types := recorded(t, methods, 14)
	sample := func(flag bool, count int64, ratio float64) map[string]any {
		return map[string]any{"flag": flag, "count": count, "ratio": ratio}
	}
	calls := map[string]struct {
		in       map[string]any
		returned any
		out      map[string]any
	}{
		"Mixed":       {map[string]any{"a": true, "b": 1.5, "c": int64(-2)}, int64(4660), map[string]any{"o1": true, "o2": -2.5}},
		"Interleaved": {map[string]any{"x": int64(9), "y": uint64(4000000000)}, true, map[string]any{"total": int64(305419896), "part": int64(-3)}},
		"Text":        {map[string]any{"s": "Gr\u00fc\u00dfe", "n": int64(5)}, "xyz", map[string]any{}},
		"Structure":   {map[string]any{"n": uint64(7), "s": sample(true, 77, -0.25)}, sample(false, -77, 0.5), map[string]any{"ok": true}},
		"Lists":       {map[string]any{"n": uint64(3), "samples": []any{int64(100), int64(-200), int64(32767)}}, []any{int64(-200), int64(32767)}, map[string]any{"totals": []any{int64(32667), int64(-70000)}}},
		"Exchange":    {map[string]any{"add": int64(-5), "total": int64(70000)}, true, map[string]any{"total": int64(69995), "old": int64(70000)}},
		"Nothing":     {map[string]any{}, nil, map[string]any{}},
	}
	want := golden(t)
	if len(want) != len(calls) {
		t.Fatalf("%d calls, but %d in testdata", len(calls), len(want))
	}
	for name, c := range calls {
		m, err := types.Method("fb_calls", strings.ToLower(name))
		if err != nil || m.Name != name {
			t.Errorf("%s: %+v, %v", name, m, err)
			continue
		}
		codec, err := types.MethodCodec(m)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		input, result := want[name][0], want[name][1]
		if codec.InputSize() != len(input) || codec.ResultSize() != len(result) || codec.Method().Name != name {
			t.Errorf("%s: %d and %d bytes", name, codec.InputSize(), codec.ResultSize())
		}
		if b, err := codec.EncodeInputs(c.in); err != nil || !bytes.Equal(b, input) {
			t.Errorf("%s: %x, %v", name, b, err)
		}
		if v, err := codec.DecodeInputs(input); err != nil || !reflect.DeepEqual(v, c.in) {
			t.Errorf("%s: %v, %v", name, v, err)
		}
		if b, err := codec.EncodeResult(input, c.returned, c.out); err != nil || !bytes.Equal(b, result) {
			t.Errorf("%s: %x, %v", name, b, err)
		}
		if v, out, err := codec.DecodeResult(input, result); err != nil || !reflect.DeepEqual(v, c.returned) || !reflect.DeepEqual(out, c.out) {
			t.Errorf("%s: %v, %v, %v", name, v, out, err)
		}
		if _, err := codec.DecodeInputs(append(input, 0)); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
		if _, _, err := codec.DecodeResult(input, append(result, 0)); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := codec.EncodeInputs(map[string]any{"other": 1}); !errors.Is(err, ErrValue) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := codec.EncodeResult(input, "a value", c.out); !errors.Is(err, ErrValue) && name != "Text" {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := codec.EncodeResult(input, c.returned, map[string]any{"other": 1}); !errors.Is(err, ErrValue) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := types.Method("FB_Calls", "Other"); !errors.Is(err, ErrNoMethod) {
		t.Error(err)
	}
	if _, err := types.Encode("FB_Calls", map[string]any{"number": 1}); !errors.Is(err, ErrUnsupportedType) {
		t.Error(err)
	}
}

func TestMethodNames(t *testing.T) {
	fb := DataType{Name: "FB", DataType: 65, Flags: TypeFlagMethods, Methods: []Method{{Name: "Start", VTableIndex: 1}, {Name: "stop"}, {Name: "Stop"}, {Name: "In#Start"}, {}}}
	types := table(t, fb, DataType{Name: "Alias", Type: "FB", DataType: 65}, structure("S", 2, item("i", "INT", 2, 0, 2)),
		DataType{Name: "Unreadable", DataType: 65, Flags: TypeFlagMethods}, DataType{Name: "Number", Type: "INT", DataType: 2, Size: 2})
	for _, name := range []string{"start", "Start", "START"} {
		if m, err := types.Method("ALIAS", name); err != nil || m.VTableIndex != 1 {
			t.Errorf("%s: %+v, %v", name, m, err)
		}
	}
	for _, name := range []string{"stop", "Stop", "STOP", "In#Start", "", " ", "Start\x00"} {
		if m, err := types.Method("FB", name); !errors.Is(err, ErrMalformed) {
			t.Errorf("%q: %+v, %v", name, m, err)
		}
	}
	for _, name := range []string{"", "In#Start"} {
		if _, err := types.MethodCodec(Method{Name: name}); !errors.Is(err, ErrMalformed) {
			t.Errorf("%q: %v", name, err)
		}
	}
	for _, address := range []string{"", "#", "a", "a#", "#b", "a##b", "a#b#c", "a#b#", " #b", "a\x00#b"} {
		if i, m, err := SplitMethodAddress(address); !errors.Is(err, ErrMalformed) || i+m != "" {
			t.Errorf("%q: %q, %q, %v", address, i, m, err)
		}
	}
	if i, m, err := SplitMethodAddress("Main.a[1].b#Start"); err != nil || i != "Main.a[1].b" || m != "Start" {
		t.Error(i, m, err)
	}
	for _, typ := range []string{"S", "Number", "INT", "POINTER TO FB", "unknown"} {
		if _, err := types.Method(typ, "Start"); !errors.Is(err, ErrNoMethod) {
			t.Errorf("%s: %v", typ, err)
		}
	}
	if _, err := types.Method("Unreadable", "Start"); !errors.Is(err, ErrMalformed) {
		t.Error(err)
	}
	if _, err := (*Types)(nil).Method("FB", "Start"); !errors.Is(err, ErrNoMethod) {
		t.Error(err)
	}
}

// Nothing is called whose inputs or result could not be converted safely.
func TestMethodCodecRefuses(t *testing.T) {
	in, out := ParameterFlagIn, ParameterFlagOut
	two := []Dimension{{0, 2}}
	types := table(t,
		DataType{Name: "ARRAY [0..1] OF INT", Type: "INT", DataType: 2, Size: 4, Dimensions: two},
		DataType{Name: "T_Array", Type: "ARRAY [0..1] OF INT", DataType: 2, Size: 4},
		DataType{Name: "PVOID", Type: "UXINT", DataType: 65, Size: 8},
		DataType{Name: "ARRAY [0..1] OF PVOID", Type: "PVOID", DataType: 65, Size: 16, Dimensions: two},
		structure("S_Pointer", 8, item("p", "PVOID", 65, 0, 8)),
		structure("S_Deep", 8, item("s", "S_Pointer", 65, 0, 8)),
		structure("S_PointerArray", 16, DataType{Name: "p", Type: "PVOID", DataType: 65, Size: 16, Dimensions: two}),
		structure("S_Overlap", 6, item("a", "DINT", 3, 0, 4), item("b", "DINT", 3, 2, 4)),
		structure("S_Array", 4, DataType{Name: "a", Type: "INT", DataType: 2, Size: 4, Dimensions: two}),
		DataType{Name: "FB", DataType: 65, Size: 2, Flags: TypeFlagMethods, Members: []DataType{item("i", "INT", 2, 0, 2)}},
		DataType{Name: "I_Interface", DataType: 65, Size: 8},
	)
	with := func(p ...Parameter) Method { return Method{Name: "M", Parameters: p} }
	length := param("s", "INT", 2, 2, in)
	length.LengthIs = 1
	for name, m := range map[string]Method{
		"not callable":        {Name: "M", Flags: MethodFlagNotCallable},
		"pointers":            with(param("a", "ARRAY [0..1] OF PVOID", 65, 16, in)),
		"pointer":             with(param("a", "POINTER TO INT", 0, 8, in)),
		"reference":           with(param("a", "REFERENCE TO INT", 0, 8, in)),
		"pointer inside":      with(param("a", "S_Pointer", 65, 8, in)),
		"pointer deep inside": with(param("a", "S_Deep", 65, 8, in)),
		"pointers in array":   with(param("a", "S_PointerArray", 65, 16, in)),
		"pointer out":         with(param("a", "S_Pointer", 65, 8, out)),
		"pointer returned":    {Name: "M", ReturnType: "S_Pointer", ReturnDataType: 65, ReturnSize: 8},
		"overlapping":         with(param("a", "S_Overlap", 65, 6, out)),
		"function block":      with(param("a", "FB", 65, 2, in)),
		"interface":           with(param("a", "I_Interface", 65, 8, in)),
		"unknown type":        with(param("a", "Other", 65, 8, in)),
		"wrong size":          with(param("a", "INT", 2, 4, in)),
		"wrong return size":   {Name: "M", ReturnType: "INT", ReturnDataType: 2, ReturnSize: 4},
		"return without type": {Name: "M", ReturnSize: 4},
		"neither":             with(param("a", "INT", 2, 2, 0)),
		"by reference only":   with(param("a", "INT", 2, 2, ParameterFlagReference)),
		"out by pointer":      with(param("a", "INT", 2, 2, out|ParameterFlagOutPointer)),
		"dimensions":          with(param("a", "INT", 2, 2, in|0x10)),
		"length elsewhere":    with(length),
	} {
		if _, err := types.MethodCodec(m); !errors.Is(err, ErrUnsupportedType) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, m := range map[string]Method{
		"no name":   with(param("", "INT", 2, 2, in)),
		"same name": with(param("a", "INT", 2, 2, in), param("A", "INT", 2, 2, out)),
	} {
		if _, err := types.MethodCodec(m); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
	sized := func(typ string, of uint16, flags uint32) Parameter {
		p := param("p", typ, 65, 8, flags)
		p.LengthIs = of
		return p
	}
	n := param("n", "INT", 2, 2, in)
	for name, m := range map[string]Method{
		"no such parameter":    with(n, sized("POINTER TO BYTE", 3, in)),
		"behind it":            with(sized("POINTER TO BYTE", 2, in), n),
		"itself":               with(sized("POINTER TO BYTE", 1, in)),
		"in an output":         with(param("n", "INT", 2, 2, out), sized("POINTER TO BYTE", 1, in)),
		"in a number":          with(param("n", "REAL", 4, 4, in), sized("POINTER TO BYTE", 1, in)),
		"in a pointer":         with(n, sized("POINTER TO BYTE", 1, in), sized("POINTER TO BYTE", 2, in)),
		"a pointer to numbers": with(n, sized("POINTER TO INT", 1, in)),
		"a PVOID":              with(n, sized("PVOID", 1, in)),
		"neither in nor out":   with(n, sized("POINTER TO BYTE", 1, ParameterFlagOutPointer)),
	} {
		if name == "in a pointer" {
			m.Parameters[2].Name = "q"
		}
		if _, err := types.MethodCodec(m); !errors.Is(err, ErrUnsupportedType) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The parameters share one budget, so that a small table cannot cause work
// without bounds.
func TestMethodCodecLimits(t *testing.T) {
	big := DataType{Name: "B", Size: 1000, DataType: 65, Members: []DataType{{Name: "a", Type: "SINT", DataType: 16, Size: 1000, Dimensions: []Dimension{{0, 1000}}}}}
	m := Method{Name: "M"}
	for i := range 3 {
		m.Parameters = append(m.Parameters, param(string(rune('a'+i)), "B", 65, 1000, ParameterFlagIn))
	}
	for limits, bad := range map[TypeLimits]bool{{Values: 2900}: true, {Bytes: 2999}: true, {}: false} {
		types, err := NewTypes([]DataType{big}, limits)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := types.MethodCodec(m); errors.Is(err, ErrTypeLimit) != bad {
			t.Errorf("%+v: %v", limits, err)
		}
	}
}

func TestMethodEntries(t *testing.T) {
	fb := DataType{Name: "FB", DataType: 65, Size: 2, Flags: TypeFlagDataType | TypeFlagMethods, Members: []DataType{item("i", "INT", 2, 0, 2)}, Methods: []Method{
		{Name: "A", Comment: "c", ReturnType: "INT", ReturnSize: 2, ReturnAlign: 2, ReturnDataType: 2, VTableIndex: 4, Flags: MethodFlagPLCCall, Parameters: []Parameter{
			{Name: "x", Type: "DINT", Comment: "d", Size: 4, Align: 4, DataType: 3, Flags: ParameterFlagIn, LengthIs: 1}, param("y", "BYTE", 17, 1, ParameterFlagOut)}},
		{Name: "B", VTableIndex: math.MaxUint32},
	}}
	fb.Members[0].Flags = TypeFlagDataItem
	b, err := fb.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, rest, err := ParseDataType(b); err != nil || len(rest) != 0 || !reflect.DeepEqual(got, fb) {
		t.Errorf("%+v, %v", got, err)
	}
	plain := fb
	plain.Methods = nil
	plain.Flags &^= TypeFlagMethods
	head, err := plain.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	// Whatever is wrong with the methods, the entry can be used for values.
	parse := func(tail []byte) DataType {
		e := append(bytes.Clone(head), tail...)
		le.PutUint32(e, uint32(len(e)))
		le.PutUint32(e[28:], fb.Flags)
		got, _, err := ParseDataType(e)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	tail := b[len(head):]
	for n := range len(tail) {
		if got := parse(tail[:n]); got.Methods != nil || len(got.Members) != 1 {
			t.Fatalf("%d bytes: %+v", n, got.Methods)
		}
	}
	first := 2 + methodFixed + 2 + 4 + 2 // the first parameter
	for name, c := range map[string][2]int{"count": {0, 9}, "length": {2, 3}, "shorter": {2, 60}, "version": {6, 2}, "name": {2 + 48, 9}, "parameters": {2 + 54, 9},
		"parameter length": {first, 2}, "parameter longer": {first, 255}, "parameter name": {first + 42, 60}} {
		bad := bytes.Clone(tail)
		bad[c[0]] = byte(c[1])
		if got := parse(bad); got.Methods != nil {
			t.Errorf("%s: %+v", name, got.Methods)
		}
	}
	if got := parse([]byte{0, 0}); got.Methods == nil || len(got.Methods) != 0 {
		t.Errorf("no methods: %+v", got.Methods)
	}
	long := strings.Repeat("x", 65536)
	for name, m := range map[string]Method{
		"name": {Name: long}, "text": {Name: "\u20ac"}, "parameters": {Parameters: make([]Parameter, 65536)},
		"parameter name": {Parameters: []Parameter{{Name: long}}}, "parameter text": {Parameters: []Parameter{{Type: "\u20ac"}}},
	} {
		if _, err := (DataType{Methods: []Method{m}}).Append(nil); !errors.Is(err, ErrMalformed) && !errors.Is(err, ErrValue) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := (DataType{Methods: make([]Method, 65536)}).Append(nil); !errors.Is(err, ErrMalformed) {
		t.Error(err)
	}
}

// fuzzMethod checks that a method that is accepted can be called with whatever
// it decodes, and that its result can be read.
func fuzzMethod(t *testing.T, types *Types, m Method, data []byte) {
	codec, err := types.MethodCodec(m)
	if err != nil || codec.InputSize() > 4096 || codec.ResultSize() > 4096 {
		return
	}
	for _, p := range m.Parameters {
		if e, ok := types.Lookup(p.Type); ok && e.Flags&typeFlagsAddress != 0 {
			t.Fatalf("%s: %s is flagged as an address", m.Name, p.Type)
		}
	}
	in := make([]byte, codec.InputSize(), codec.InputSize()+len(data))
	if copy(in, data); codec.Counted() {
		in = append(in, data...)
	}
	n, size, err := codec.Sizes(in)
	if err != nil {
		return
	}
	out := make([]byte, size)
	in = in[:n]
	copy(out, data)
	if v, err := codec.DecodeInputs(in); err == nil {
		if b, err := codec.EncodeInputs(v); err == nil && len(b) != len(in) {
			t.Fatalf("%s: %d bytes, want %d", m.Name, len(b), len(in))
		}
	}
	if v, o, err := codec.DecodeResult(in, out); err == nil {
		if b, err := codec.EncodeResult(in, v, o); err == nil && len(b) != len(out) {
			t.Fatalf("%s: %d bytes, want %d", m.Name, len(b), len(out))
		}
	}
}

// A conversion that fails gives no value, only an error. The codec has converted
// zeros with the same limits, so here they shrink after that.
func TestMethodCodecDecodeFails(t *testing.T) {
	types := table(t, structure("S", 2, item("a", "INT", 2, 0, 2)))
	for name, m := range map[string]Method{
		"return value": {Name: "M", ReturnType: "S", ReturnDataType: 65, ReturnSize: 2},
		"o":            {Name: "M", Parameters: []Parameter{param("o", "S", 65, 2, ParameterFlagOut)}},
	} {
		types.limits.Values = 100
		c, err := types.MethodCodec(m)
		if err != nil {
			t.Fatal(err)
		}
		types.limits.Values = 1
		if v, out, err := c.DecodeResult(nil, make([]byte, 2)); !errors.Is(err, ErrTypeLimit) || !strings.Contains(err.Error(), name) || v != nil || out != nil {
			t.Errorf("%s: %v, %v, %v", name, v, out, err)
		}
	}
}

func TestEntrySize(t *testing.T) {
	if b, err := withSize(make([]byte, 5), 1, math.MaxUint32); err != nil || !bytes.Equal(b, []byte{0, 255, 255, 255, 255}) {
		t.Errorf("%x, %v", b, err)
	}
	if b, err := withSize(make([]byte, 5), 1, math.MaxUint32+1); b != nil || !errors.Is(err, ErrMalformed) {
		t.Errorf("%x, %v", b, err)
	}
}

// An entry that describes nothing has no methods.
func TestNoMethodOfUnknownType(t *testing.T) {
	if _, err := table(t, DataType{Name: "T", DataType: 65, Size: 8}).Method("T", "Start"); !errors.Is(err, ErrNoMethod) {
		t.Error(err)
	}
}

// What the .NET client 8.0.123 sent and read on 2026-12-27; see docs/STANDARDS.md. Behind
// the inputs with a pointer, it also sent zeros.
func TestMethodCodecObserved(t *testing.T) {
	const in, out, ref = ParameterFlagIn, ParameterFlagOut, ParameterFlagReference
	three, square := "ARRAY [0..2] OF INT", "ARRAY [0..1,0..1] OF INT"
	types := table(t, DataType{Name: three, Type: "INT", DataType: 2, Size: 6, Dimensions: []Dimension{{0, 3}}},
		DataType{Name: "T_Three", Type: three, DataType: 2, Size: 6},
		DataType{Name: square, Type: "INT", DataType: 2, Size: 8, Dimensions: []Dimension{{0, 2}, {0, 2}}})
	k, n, z := param("k", "INT", 2, 2, in), param("n", "INT", 2, 2, in), param("z", "INT", 2, 2, in)
	p := func(flags uint32) Parameter {
		p := param("p", "POINTER TO BYTE", 65, 8, flags)
		p.LengthIs = 1
		return p
	}
	method := func(p ...Parameter) Method {
		return Method{Name: "M", ReturnType: "DINT", ReturnDataType: 3, ReturnSize: 4, Parameters: p}
	}
	list := func(v ...int64) []any {
		out := make([]any, len(v))
		for i := range v {
			out[i] = v[i]
		}
		return out
	}
	type values = map[string]any
	raw := []byte{17, 18, 19}
	for name, c := range map[string]struct {
		m             Method
		in            values
		inputs        string
		returned      any
		out           values
		result        string
		inSize, sized int
	}{
		"array in":        {method(k, param("a", three, 2, 6, in)), values{"k": int64(7), "a": list(1, 2, 3)}, "0700010002000300", int64(67305985), values{}, "01020304", 8, 8},
		"array out":       {method(k, param("a", "T_Three", 2, 6, out)), values{"k": int64(7)}, "0700", int64(67305985), values{"a": list(1541, 2055, 2569)}, "0102030405060708090a", 2, 10},
		"array returned":  {Method{Name: "M", ReturnType: three, ReturnDataType: 2, ReturnSize: 6, Parameters: []Parameter{k}}, values{"k": int64(7)}, "0700", list(513, 1027, 1541), values{}, "010203040506", 2, 6},
		"two dimensions":  {method(param("a", square, 2, 8, in)), values{"a": []any{list(1, 2), list(3, 4)}}, "0100020003000400", int64(67305985), values{}, "01020304", 8, 4},
		"in and out":      {method(k, param("v", "DINT", 3, 4, in|out)), values{"k": int64(7), "v": int64(99)}, "070063000000", int64(67305985), values{"v": int64(134678021)}, "0102030405060708", 6, 8},
		"by reference":    {method(k, param("v", "DINT", 3, 4, in|out|ref)), values{"k": int64(7), "v": int64(99)}, "070063000000", int64(67305985), values{"v": int64(134678021)}, "0102030405060708", 6, 8},
		"in by reference": {method(k, param("v", "DINT", 3, 4, in|ref)), values{"k": int64(7), "v": int64(99)}, "070063000000", int64(67305985), values{}, "01020304", 6, 4},
		"bytes in":        {method(n, p(in), z), values{"n": int64(3), "p": raw, "z": int64(9)}, "03001112130900", int64(67305985), values{}, "01020304", 7, 4},
		"no bytes":        {method(n, p(in), z), values{"n": int64(0), "p": []byte{}, "z": int64(9)}, "00000900", int64(67305985), values{}, "01020304", 4, 4},
		"bytes out":       {method(n, p(out|ParameterFlagOutPointer), param("z", "INT", 2, 2, out)), values{"n": int64(3)}, "0300", int64(67305985), values{"p": []byte{5, 6, 7}, "z": int64(2312)}, "010203040506070809", 2, 9},
		"bytes both":      {method(n, p(in|out)), values{"n": int64(3), "p": raw}, "0300111213", int64(67305985), values{"p": []byte{5, 6, 7}}, "01020304050607", 5, 7},
	} {
		codec, err := types.MethodCodec(c.m)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		inputs, result := unhex(t, c.inputs), unhex(t, c.result)
		if b, err := codec.EncodeInputs(c.in); err != nil || !bytes.Equal(b, inputs) {
			t.Errorf("%s: %x, %v", name, b, err)
		}
		if v, err := codec.DecodeInputs(inputs); err != nil || !reflect.DeepEqual(v, c.in) {
			t.Errorf("%s: %v, %v", name, v, err)
		}
		if b, err := codec.EncodeResult(inputs, c.returned, c.out); err != nil || !bytes.Equal(b, result) {
			t.Errorf("%s: %x, %v", name, b, err)
		}
		if r, v, err := codec.DecodeResult(inputs, result); err != nil || !reflect.DeepEqual(r, c.returned) || !reflect.DeepEqual(v, c.out) {
			t.Errorf("%s: %v, %v, %v", name, r, v, err)
		}
		if in, out, err := codec.Sizes(append(inputs, 0, 0)); err != nil || in != len(inputs) || out != len(result) || codec.Counted() != strings.Contains(name, "bytes") {
			t.Errorf("%s: %d and %d bytes, %v", name, in, out, err)
		}
		short := inputs[:len(inputs)-1]
		_, _, err = codec.Sizes(short)
		_, in := codec.DecodeInputs(short)
		_, _, decode := codec.DecodeResult(short, result)
		_, encode := codec.EncodeResult(short, c.returned, c.out)
		for i, err := range []error{in, err, decode, encode} {
			if errors.Is(err, ErrMalformed) != (i == 0 || codec.Counted()) {
				t.Errorf("%s: short inputs: %v", name, err)
			}
		}
	}

	small, err := NewTypes(nil, TypeLimits{Bytes: 10})
	if err != nil {
		t.Fatal(err)
	}
	q := p(in)
	q.Name = "q"
	in2, err := small.MethodCodec(method(n, p(in), q))
	if err != nil {
		t.Fatal(err)
	}
	both, err := small.MethodCodec(method(n, p(in|out)))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		err  func() error
		want error
	}{
		"a wrong length":    {func() error { _, err := in2.EncodeInputs(values{"n": 2, "p": raw, "q": raw}); return err }, ErrValue},
		"no bytes":          {func() error { _, err := in2.EncodeInputs(values{"n": 3, "p": "abc", "q": raw}); return err }, ErrValue},
		"negative":          {func() error { _, err := in2.EncodeInputs(values{"n": -1, "p": raw, "q": raw}); return err }, ErrMalformed},
		"a length too long": {func() error { _, err := in2.EncodeInputs(values{"n": 11, "p": raw, "q": raw}); return err }, ErrTypeLimit},
		"too many":          {func() error { _, err := in2.EncodeInputs(values{"n": 5, "p": raw, "q": raw}); return err }, ErrValue},
		"too many together": {func() error {
			five := make([]byte, 5)
			_, err := in2.EncodeInputs(values{"n": 5, "p": five, "q": five})
			return err
		}, ErrTypeLimit},
		"the bytes missing": {func() error { _, _, err := in2.Sizes([]byte{4, 0, 1, 2, 3, 4, 5}); return err }, ErrMalformed},
		"a negative length": {func() error { _, _, err := in2.Sizes([]byte{255, 255, 1}); return err }, ErrMalformed},
		"a large result":    {func() error { _, _, err := both.Sizes([]byte{7, 0, 1, 2, 3, 4, 5, 6, 7}); return err }, ErrTypeLimit},
	} {
		if err := c.err(); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The limit is for all inputs together, with those of a fixed size: 10 bytes, and one more.
	last, err := small.MethodCodec(method(n, p(in), param("r", "DINT", 3, 4, in)))
	if err != nil {
		t.Fatal(err)
	}
	for bytes, want := range map[int]error{3: nil, 4: nil, 5: ErrTypeLimit} { // of 10, for p
		b, err := last.EncodeInputs(values{"n": bytes, "p": make([]byte, bytes), "r": 1})
		if !errors.Is(err, want) || err == nil && len(b) != 6+bytes {
			t.Errorf("%d bytes and 6: %x, %v", bytes, b, err)
		}
		b = append([]byte{byte(bytes), 0}, make([]byte, bytes+4)...)
		if in, _, err := last.Sizes(b); !errors.Is(err, want) || err == nil && in != len(b) {
			t.Errorf("sizes of %d bytes and 6: %d, %v", bytes, in, err)
		}
		if _, err := last.DecodeInputs(b); !errors.Is(err, want) {
			t.Errorf("%d bytes and 6 decoded: %v", bytes, err)
		}
	}
	for bytes, want := range map[int]error{4: nil, 5: ErrTypeLimit} { // for p and for q
		v := values{"n": bytes, "p": make([]byte, bytes), "q": make([]byte, bytes)}
		if _, err := in2.EncodeInputs(v); !errors.Is(err, want) {
			t.Errorf("twice %d bytes and 2: %v", bytes, err)
		}
		b := append([]byte{byte(bytes), 0}, make([]byte, 2*bytes)...)
		if _, err := in2.DecodeInputs(b); !errors.Is(err, want) {
			t.Errorf("twice %d bytes and 2 decoded: %v", bytes, err)
		}
	}
	small.limits.Values = -1
	if _, _, err := in2.Sizes([]byte{1, 0, 1, 1}); !errors.Is(err, ErrTypeLimit) {
		t.Error(err)
	}
}
