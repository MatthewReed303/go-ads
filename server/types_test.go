// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

func TestTypes(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		d, ctx := dial(t, b), t.Context()
		if types, err := d.Types(ctx); err != nil || len(types.List()) != 3 { // the elementary types of the symbols
			t.Errorf("%+v, %v", types, err)
		}
		state := adscodec.DataType{Name: "E_State", Type: "INT", DataType: 2, Size: 2, Enum: []adscodec.EnumValue{{Name: "Off", Value: 0}, {Name: "On", Value: 1}}}
		motor := adscodec.DataType{Name: "ST_Motor", DataType: 65, Size: 8, Members: []adscodec.DataType{
			{Name: "state", Type: "E_State", DataType: 2, Size: 2}, {Name: "speed", Type: "REAL", DataType: 4, Offset: 4, Size: 4}}}
		motors := adscodec.DataType{Name: "ARRAY [1..2] OF ST_Motor", Type: "ST_Motor", DataType: 65, Size: 16, Dimensions: []adscodec.Dimension{{Lower: 1, Length: 2}}}
		if err := b.AddTypes(state, motor); err != nil {
			t.Fatal(err)
		}
		if err := b.AddTypes(motors); err != nil {
			t.Fatal(err)
		}
		motor.Members[0].Name = "changed" // the server has a copy
		for _, s := range []server.Symbol{{Name: "T.motors", Type: motors.Name, Writable: true}, {Name: "T.state", Type: "E_State"}} {
			if err := b.AddSymbol(s); err != nil {
				t.Fatal(err)
			}
		}
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if e, ok := types.Lookup("ST_Motor"); len(types.List()) != 3+4 || !ok || e.Members[0].Name != "state" || e.Flags != adscodec.TypeFlagDataType {
			t.Errorf("%+v", types.List())
		}
		if err := client.Write[any](ctx, types, "T.motors", []any{map[string]any{"state": "On", "speed": 1.5}, map[string]any{"state": 0, "speed": 0}}); err != nil {
			t.Fatal(err)
		}
		want := []any{map[string]any{"state": int64(1), "speed": 1.5}, map[string]any{"state": int64(0), "speed": 0.0}}
		if v, err := client.Read[any](ctx, types, "T.motors"); err != nil || !reflect.DeepEqual(v, want) {
			t.Errorf("%v, %v", v, err)
		}
		if s, err := d.Symbol(ctx, "T.state"); err != nil || s.DataType != 2 || s.Size != 2 {
			t.Errorf("%+v, %v", s, err)
		}
		code(t, "read-only", client.Write[any](ctx, types, "T.state", "On"), adscodec.CodeInvalidAccess)

		// The server changes: the table is not used for a write any more.
		if err := types.Check(ctx); err != nil {
			t.Error(err)
		}
		if err := b.AddTypes(adscodec.DataType{Name: "T_New", Type: "INT", DataType: 2, Size: 2}); err != nil {
			t.Fatal(err)
		}
		if err := client.Write[any](ctx, types, "T.motors", want); !errors.Is(err, client.ErrStaleTypes) || !errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
		if types, err = d.Types(ctx); err != nil {
			t.Fatal(err)
		}
		if err := client.Write[any](ctx, types, "T.motors", want); err != nil {
			t.Error(err)
		}

		raw, err := d.ReadWrite(ctx, adscodec.GroupTypeByName, 0, 4096, []byte("e_state\x00"))
		if err != nil {
			t.Fatal(err)
		}
		if e, _, err := adscodec.ParseDataType(raw); err != nil || e.Name != "E_State" || len(e.Enum) != 2 {
			t.Errorf("%+v, %v", e, err)
		}
		_, err = d.ReadWrite(ctx, adscodec.GroupTypeByName, 0, 4096, []byte("nope\x00"))
		code(t, "unknown type", err, adscodec.CodeSymbolNotFound)
	})
}

func TestMembers(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		in := adscodec.DataType{Name: "in", DataType: 65, Size: 4, Members: []adscodec.DataType{{Name: "a", Type: "INT", DataType: 2, Size: 2}, {Name: "b", Type: "INT", Comment: "the b", DataType: 2, Offset: 2, Size: 2}}}
		if err := b.AddTypes(in, adscodec.DataType{Name: "alias", Type: "in", DataType: 65, Size: 4},
			adscodec.DataType{Name: "grid", Type: "alias", DataType: 65, Size: 24, Dimensions: []adscodec.Dimension{{Lower: -1, Length: 2}, {Lower: 1, Length: 3}}},
			adscodec.DataType{Name: "opaque", Type: "opaque", DataType: 65, Size: 4},
			adscodec.DataType{Name: "none", Type: "INT", DataType: 2, Dimensions: []adscodec.Dimension{{Length: 1 << 20}}},
			adscodec.DataType{Name: "out", DataType: 65, Size: 40, Members: []adscodec.DataType{{Name: "g", Type: "grid", DataType: 65, Offset: 4, Size: 24},
				{Name: "bit", Type: "BIT", DataType: 33, Offset: 13, Size: 1, Flags: adscodec.TypeFlagBitValues}, {Name: "bits", Type: "BYTE", DataType: 17, Size: 2, Flags: adscodec.TypeFlagBitValues}, {Name: "static", Type: "INT", DataType: 2, Size: 2, Flags: adscodec.TypeFlagStatic},
				{Name: "off", Type: "INT", DataType: 2, Offset: adscodec.OffsetNone, Size: 2}, {Name: "x", Type: "opaque", DataType: 65, Offset: 28, Size: 4}, {Name: "none", Type: "none", DataType: 65, Offset: 32}}}); err != nil {
			t.Fatal(err)
		}
		data := make([]byte, 40)
		for i := range data {
			data[i] = byte(i)
		}
		for _, s := range []server.Symbol{{Name: "M.o", Type: "out", Data: data, Writable: true}, {Name: "M.fixed", Type: "in"}} {
			if err := b.AddSymbol(s); err != nil {
				t.Fatal(err)
			}
		}
		d, ctx := dial(t, b), t.Context()
		whole, err := d.Symbol(ctx, "M.o")
		if err != nil {
			t.Fatal(err)
		}
		// Row 1 of 2, column 2 of 3: element 4, 4 bytes each, behind the 4 of the structure.
		s, err := d.Symbol(ctx, "m.O.G[0,2].B")
		if want := (adscodec.Symbol{Name: "M.o.g[0,2].b", Type: "INT", Comment: "the b", Group: server.SymbolGroup, Offset: whole.Offset + 4 + 16 + 2, Size: 2, DataType: 2}); err != nil || !reflect.DeepEqual(s, want) {
			t.Errorf("%+v, %v; want %+v", s, err, want)
		}
		if err := client.Write[any](ctx, d, "M.o.g[0,2].b", 0x5A5B); err != nil {
			t.Error(err)
		}
		data[22], data[23] = 0x5B, 0x5A
		if got, err := b.Value("M.o"); err != nil || !bytes.Equal(got, data) {
			t.Errorf("%x, %v", got, err)
		}
		if err := b.SetValue("M.o.g[-1,1]", []byte{9, 9, 9, 9}); err != nil {
			t.Error(err)
		}
		if v, err := client.Read[any](ctx, d, "M.o.g[-1,1].a"); err != nil || v != int64(0x0909) {
			t.Error(v, err)
		}
		if err := b.AddSymbol(server.Symbol{Name: "M.o.g.c", Type: "INT"}); !errors.Is(err, server.ErrSymbol) {
			t.Errorf("a part that the type does not have: %v", err)
		}
		code(t, "a member of a read-only symbol", client.Write[any](ctx, d, "M.fixed.a", 1), adscodec.CodeInvalidAccess)
		for _, name := range []string{"M.o.", "M.o.nope", "M.o[0]", "M.o.g[0]", "M.o.g[0,4]", "M.o.g[-2,1]", "M.o.g[1,1]", "M.o.g[0,x]", "M.o.g[0,2", "M.o.g[0,2]b", "M.o.g[0,2]..b",
			"M.o.g.b", "M.o.bits", "M.o.bit.x", "M.o.static", "M.o.off", "M.o.x.y", "M.o.none[0]", "M.o.g[0,2].b.c", "M.x.a", "M.", ".", "[", "M.o.g[]"} {
			_, err := d.Symbol(ctx, name)
			code(t, name, err, adscodec.CodeSymbolNotFound)
		}
	})
}

func TestTypesRefused(t *testing.T) {
	s, err := server.New(plc, server.WithLimits(server.Limits{FrameData: 4096}))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddTypes(adscodec.DataType{Name: "T", Type: "INT", DataType: 2, Size: 2}); err != nil {
		t.Fatal(err)
	}
	bits := adscodec.DataType{Name: "b", Type: "BIT", DataType: 33, Offset: 15, Size: 1, Flags: adscodec.TypeFlagBitValues}
	for name, e := range map[string]adscodec.DataType{
		"no name":                         {},
		"zero byte":                       {Name: "a\x00"},
		"zero byte in the type":           {Name: "a", Type: "IN\x00T", Size: 2},
		"zero byte in the type of a part": {Name: "a", Size: 2, Members: []adscodec.DataType{{Name: "m", Type: "IN\x00T", Size: 2}}},
		"exists":                          {Name: "t"},
		"member":                          {Name: "a", Size: 2, Members: []adscodec.DataType{{Name: "m", Offset: 1, Size: 2}}},
		"bit":                             {Name: "a", Size: 1, Members: []adscodec.DataType{bits}},
		"not 1252":                        {Name: "\u4e2d"},
		"itself":                          {Name: "a", Type: "b", Dimensions: []adscodec.Dimension{{Length: 1}}, Members: nil},
		"too large":                       {Name: "a", Comment: strings.Repeat("x", 3000)},
	} {
		list := []adscodec.DataType{e}
		if name == "itself" {
			list = append(list, adscodec.DataType{Name: "b", Type: "a"})
		}
		if err := s.AddTypes(list...); !errors.Is(err, server.ErrType) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := s.AddTypes(adscodec.DataType{Name: "ok", Size: 2, Members: []adscodec.DataType{bits, {Name: "p", Offset: adscodec.OffsetNone, Size: 4}}}); err != nil {
		t.Errorf("after the refused ones: %v", err)
	}
	if err := s.AddSymbol(server.Symbol{Name: "x", Type: "T", Size: 4}); !errors.Is(err, server.ErrSymbol) {
		t.Error("a symbol of another size than its type")
	}
}

// A client reads text and addresses as the declarations say, wherever they are.
func TestDeclarations(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		d, ctx := dial(t, b), t.Context()
		utf8 := []adscodec.Attribute{{Name: "TcEncoding", Value: "UTF-8"}}
		names := adscodec.DataType{Name: "T_Names", Type: "STRING(7)", DataType: 30, Size: 16, Dimensions: []adscodec.Dimension{{Lower: 1, Length: 2}}}
		recipe := adscodec.DataType{Name: "ST_Recipe", DataType: 65, Size: 24, Members: []adscodec.DataType{
			{Name: "title", Type: "STRING(7)", DataType: 30, Size: 8, Attributes: utf8}, {Name: "names", Type: "T_Names", DataType: 30, Offset: 8, Size: 16, Attributes: utf8}}}
		onlyType := names // its own attribute is no declaration of a variable
		onlyType.Name, onlyType.Attributes = "T_Clear", utf8
		if err := b.AddTypes(names, onlyType, recipe); err != nil {
			t.Fatal(err)
		}
		for _, s := range []server.Symbol{
			{Name: "R.text", Type: "STRING(7)", Attributes: utf8, Writable: true}, {Name: "R.plain", Type: "STRING(7)", Writable: true},
			{Name: "R.recipe", Type: "ST_Recipe", Writable: true}, {Name: "R.names", Type: "T_Names", Attributes: utf8, Writable: true},
			{Name: "R.unclear", Type: "T_Clear", Writable: true},
		} {
			if err := b.AddSymbol(s); err != nil {
				t.Fatal(err)
			}
		}
		if typ, err := d.Type(ctx, "ST_Recipe"); err != nil || typ.Name != "ST_Recipe" || len(typ.Members) != 2 {
			t.Errorf("%+v, %v", typ, err)
		}
		if s, err := d.Symbol(ctx, "R.recipe.names[2]"); err != nil || !reflect.DeepEqual(s.Attributes, utf8) {
			t.Errorf("%+v, %v", s, err)
		}
		if s, err := d.Symbol(ctx, "R.unclear[1]"); err != nil || len(s.Attributes) != 0 {
			t.Errorf("%+v, %v", s, err)
		}
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := client.Write[any](ctx, types, "R.unclear[1]", "\u00e9"); !errors.Is(err, adscodec.ErrUnsupportedType) {
			t.Error(err)
		}
		const text = "b\u20ac\u00e9"
		for _, name := range []string{"R.text", "R.recipe.title", "R.recipe.names[2]", "R.names[1]"} {
			if err := client.Write[any](ctx, types, name, text); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			h, err := client.Open[any](ctx, types, name)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := h.Raw().Read(ctx)
			if err != nil || string(raw[:6]) != text {
				t.Errorf("%s: %x, %v", name, raw, err)
			}
			if v, err := h.Decode(raw); err != nil || v != text {
				t.Errorf("%s: %v, %v", name, v, err)
			}
			if err := h.Close(ctx); err != nil {
				t.Error(err)
			}
		}
		if v, err := client.Read[any](ctx, types, "R.recipe"); err != nil || !reflect.DeepEqual(v, map[string]any{"title": text, "names": []any{"", text}}) {
			t.Errorf("%v, %v", v, err)
		}
		if v, err := client.Read[any](ctx, d, "R.text"); err != nil || v != text {
			t.Errorf("%v, %v", v, err)
		}
		if err := client.Write[any](ctx, d, "R.plain", text); !errors.Is(err, adscodec.ErrValue) || !errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
	})
}

// A server says that every STRING is UTF-8, and a client reads and writes it as that:
// symbols, members, and the values of a method.
func TestUTF8Strings(t *testing.T) {
	const text = "\u20ac\u00e9"
	for _, utf8 := range []bool{true, false} {
		opts, want := []server.Option(nil), "\u00e2\u0082\u00ac\u00c3\u00a9"
		if utf8 {
			opts, want = []server.Option{server.WithUTF8Strings()}, text
		}
		run(t, opts, func(t *testing.T, b *bench) {
			echo := adscodec.Method{Name: "Echo", ReturnType: "STRING(9)", ReturnSize: 10, ReturnDataType: 30,
				Parameters: []adscodec.Parameter{{Name: "s", Type: "STRING(9)", Size: 10, DataType: 30, Flags: adscodec.ParameterFlagIn}}}
			if err := b.AddTypes(adscodec.DataType{Name: "FB", DataType: 65, Size: 10, Flags: adscodec.TypeFlagMethods, Methods: []adscodec.Method{echo},
				Members: []adscodec.DataType{{Name: "s", Type: "STRING(9)", DataType: 30, Size: 10}}}); err != nil {
				t.Fatal(err)
			}
			for _, s := range []server.Symbol{{Name: "M.s", Type: "STRING(9)", Data: []byte(text + "\x00\x00\x00\x00\x00")}, {Name: "M.fb", Type: "FB", Writable: true}} {
				if err := b.AddSymbol(s); err != nil {
					t.Fatal(err)
				}
			}
			d, ctx := dial(t, b), t.Context()
			if v, err := client.Read[any](ctx, d, "M.s"); err != nil || v != want {
				t.Errorf("%q, %v", v, err)
			}
			err := client.Write[any](ctx, d, "M.fb.s", text)
			if !utf8 {
				if !errors.Is(err, client.ErrNotSent) { // the structure is not known, or no Latin-1
					t.Error(err)
				}
				return
			}
			if got, _ := b.Value("M.fb.s"); err != nil || string(got[:5]) != text {
				t.Errorf("%x, %v", got, err)
			}
			var got any
			if err := b.HandleMethod("M.fb", "Echo", func(_ context.Context, call server.Call) (server.Result, error) {
				got = call.Inputs["s"]
				return server.Result{Return: got}, nil
			}); err != nil {
				t.Fatal(err)
			}
			types, err := d.Types(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if r, err := d.CallMethod(ctx, types, "M.fb", "Echo", map[string]any{"s": text}, undetected); err != nil || got != text || r.Return != text {
				t.Errorf("%v, %v, %v", got, r, err)
			}
		})
	}
}

// Names, comments and attributes in UTF-8, and in Windows-1252 without the option.
func TestUTF8Names(t *testing.T) {
	const euro = "\u20ac"
	run(t, nil, func(t *testing.T, b *bench) {
		if err := b.AddSymbol(server.Symbol{Name: "M.\u4e2d", Type: "INT"}); !errors.Is(err, server.ErrSymbol) {
			t.Error(err)
		}
		if err := b.AddSymbol(server.Symbol{Name: "M." + euro, Type: "INT", Comment: euro}); err != nil {
			t.Fatal(err)
		}
		if s, err := dial(t, b).Symbol(t.Context(), "M."+euro); err != nil || s.Name != "M."+euro || s.Comment != euro {
			t.Errorf("%+v, %v", s, err)
		}
		if err := b.AddSymbol(server.Symbol{Name: "M.\u00e9", Type: "INT"}); err != nil {
			t.Fatal(err)
		}
		if s, err := dial(t, b).Symbol(t.Context(), "M.\u00c9"); err != nil || s.Name != "M.\u00e9" {
			t.Errorf("%+v, %v", s, err)
		}
	})
	run(t, []server.Option{server.WithUTF8Names()}, func(t *testing.T, b *bench) {
		list := []adscodec.Attribute{{Name: "unit", Value: euro}}
		if err := errors.Join(b.AddTypes(adscodec.DataType{Name: "T_" + euro, Type: "INT", DataType: 2, Size: 2}),
			b.AddSymbol(server.Symbol{Name: "M." + euro, Type: "T_" + euro, Comment: euro, Attributes: list}), b.AddSymbol(server.Symbol{Name: "N." + euro, Type: "INT", Writable: true})); err != nil {
			t.Fatal(err)
		}
		d, ctx := dial(t, b), t.Context()
		if s, err := d.Symbol(ctx, "m."+euro); err != nil || s.Name != "M."+euro || s.Type != "T_"+euro || s.Comment != euro || !slices.Equal(s.Attributes, list) {
			t.Errorf("%+v, %v", s, err)
		}
		if all, err := d.Symbols(ctx); err != nil || all[len(all)-1].Name != "N."+euro {
			t.Errorf("%+v, %v", all, err)
		}
		if err := client.Write[any](ctx, d, "N."+euro, 7); err != nil {
			t.Error(err)
		}
		if v, err := client.Read[any](ctx, d, "N."+euro); err != nil || v != int64(7) {
			t.Errorf("%v, %v", v, err)
		}
		_, err := d.ReadWrite(ctx, adscodec.GroupHandleByName, 0, 4, []byte{'M', '.', 0xff, 0})
		code(t, "no UTF-8", err, adscodec.CodeSymbolNotFound)
	})
}

// A type name with a zero byte is refused where the table takes it, also in a table that
// was read from a device: a name ends with a zero on the wire.
func TestTypeNameWithZeroIsRefused(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		upload, err := adscodec.Symbol{Name: "Mirror.x", Type: "ST_A\x00B", Size: 2, DataType: 65}.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		list, err := adscodec.ParseSymbols(upload, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.AddSymbols(list, false); !errors.Is(err, server.ErrSymbol) {
			t.Error("a table of another device:", err)
		}
		if err := b.AddSymbol(server.Symbol{Name: "Mirror.y", Type: "ST_A\x00B", Size: 2}); !errors.Is(err, server.ErrSymbol) {
			t.Error("a symbol:", err)
		}
		// The device goes on, and has neither.
		_, err = dial(t, b).ReadWrite(t.Context(), adscodec.GroupHandleByName, 0, 64, []byte("Mirror.x\x00"))
		code(t, "a handle with its type", err, adscodec.CodeSymbolNotFound)
	})
}
