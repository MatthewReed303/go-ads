// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

func TestVariant(t *testing.T) {
	run(t, []server.Option{server.WithLimits(server.Limits{FrameData: 64 << 10})}, func(t *testing.T, b *bench) {
		if err := b.AddTypes(adscodec.DataType{Name: adscodec.VariantType, DataType: 65, Size: 24},
			adscodec.DataType{Name: "ST_Pair", DataType: 65, Size: 4, Flags: adscodec.TypeFlagGUID, GUID: adscodec.GUID{1}, Members: []adscodec.DataType{{Name: "a", Type: "INT", DataType: 2, Size: 2}, {Name: "b", Type: "INT", DataType: 2, Offset: 2, Size: 2}}}); err != nil {
			t.Fatal(err)
		}
		for _, s := range []server.Symbol{{Name: "M.v", Type: adscodec.VariantType, Writable: true}, {Name: "M.fixed", Type: adscodec.VariantType}, {Name: "M.n", Type: "INT", Writable: true}} {
			if err := b.AddSymbol(s); err != nil {
				t.Fatal(err)
			}
		}
		d, ctx := dial(t, b), t.Context()
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, from := range []client.Source{d, types} {
			for _, v := range []adscodec.Variant{
				{Type: "STRING(5)", Value: "hello"}, {Type: "ST_Pair", Value: map[string]any{"a": int64(1), "b": int64(-2)}},
				{Type: "STRING(9000)", Value: strings.Repeat("x", 9000)}, {},
			} {
				if err := client.WriteVariant(ctx, from, "M.v", v); err != nil {
					t.Errorf("%s: %v", v.Type, err)
				}
				if got, err := b.Variant("m.V"); err != nil || !reflect.DeepEqual(got, v) {
					t.Errorf("%s: %+v, %v", v.Type, got, err)
				}
				if got, err := client.ReadVariant(ctx, from, "M.v"); err != nil || !reflect.DeepEqual(got, v) {
					t.Errorf("%s: %+v, %v", v.Type, got, err)
				}
			}
		}
		pairs := adscodec.Variant{Type: "ST_Pair", Value: []any{map[string]any{"a": int64(1), "b": int64(2)}}, Array: true}
		if err := b.SetVariant("M.fixed", pairs); err != nil {
			t.Error(err)
		}
		if got, err := client.ReadVariant(ctx, types, "M.fixed"); err != nil || !reflect.DeepEqual(got, pairs) {
			t.Errorf("%+v, %v", got, err)
		}

		code(t, "read-only", client.WriteVariant(ctx, types, "M.fixed", pairs), adscodec.CodeInvalidAccess)
		h, err := d.OpenHandle(ctx, "M.v$")
		if err != nil || h.Symbol().Type != adscodec.VariantType {
			t.Fatal(h, err)
		}
		if got, err := h.Read(ctx); err != nil || len(got) != 32 {
			t.Errorf("%x, %v", got, err)
		}
		code(t, "nonsense", h.Write(ctx, []byte{1, 2, 3}), adscodec.CodeInvalidData)
		code(t, "too large", h.Write(ctx, make([]byte, 40_000)), adscodec.CodeInvalidSize)
		_, err = h.Subscribe(ctx, client.SubscribeRequest{Mode: adscodec.TransOnChange}, func(client.Sample) {})
		code(t, "a subscription", err, adscodec.CodeSymbolNotFound)
		if err := h.Close(ctx); err != nil {
			t.Error(err)
		}
		_, err = d.Symbol(ctx, "M.v$")
		code(t, "its entry", err, adscodec.CodeSymbolNotFound)
		_, err = client.ReadVariant(ctx, d, "M.none")
		code(t, "no symbol", err, adscodec.CodeSymbolNotFound)

		_, noVariant := client.ReadVariant(ctx, types, "M.n")
		_, plain := client.Read[any](ctx, d, "M.v")
		for name, c := range map[string]struct{ err, want error }{
			"no VARIANT":      {noVariant, adscodec.ErrMapping},
			"write to none":   {client.WriteVariant(ctx, types, "M.n", pairs), adscodec.ErrMapping},
			"an odd value":    {client.WriteVariant(ctx, types, "M.v", adscodec.Variant{Type: "ST_Pair", Value: 1}), adscodec.ErrValue},
			"with Read":       {plain, adscodec.ErrUnsupportedType},
			"with Write":      {client.Write[any](ctx, types, "M.v", 1), adscodec.ErrUnsupportedType},
			"a cancelled one": {client.WriteVariant(ended(ctx), types, "M.v", pairs), client.ErrNotSent},
		} {
			if !errors.Is(c.err, c.want) || !errors.Is(c.err, client.ErrNotSent) {
				t.Errorf("%s: %v", name, c.err)
			}
		}
		if _, err := b.Variant("M.n"); !errors.Is(err, server.ErrSymbol) {
			t.Error(err)
		}
		for name, err := range map[string]error{"no VARIANT": b.SetVariant("M.n", pairs), "a wrong value": b.SetVariant("M.v", adscodec.Variant{Type: "INT"}), "too large": b.SetVariant("M.v", adscodec.Variant{Type: "STRING(1000)", Value: make([]string, 40), Array: true})} {
			if !errors.Is(err, server.ErrSymbol) {
				t.Errorf("%s: %v", name, err)
			}
		}

		// The bytes of the symbol are an address on a PLC, and its value may be no value.
		s, err := d.Symbol(ctx, "M.v")
		if err != nil {
			t.Fatal(err)
		}
		code(t, "its address", d.Write(ctx, s.Group, s.Offset, make([]byte, 24)), adscodec.CodeInvalidAccess)
		odd, err := (*adscodec.Types)(nil).EncodeVariant(adscodec.Variant{Type: "STRING(5)", Value: "hello"})
		if err != nil {
			t.Fatal(err)
		}
		if h, err = d.OpenHandle(ctx, "M.v$"); err != nil {
			t.Fatal(err)
		}
		if err := h.Write(ctx, odd); err != nil {
			t.Error(err)
		}
		if got, err := h.Read(ctx); err != nil || !bytes.Equal(got[:len(odd)], odd) {
			t.Errorf("%x, %v", got, err)
		}
		if err := h.Close(ctx); err != nil {
			t.Error(err)
		}

		// What changes the program between two requests is noticed.
		if err := b.AddSymbol(server.Symbol{Name: "M.new", Type: "INT"}); err != nil {
			t.Fatal(err)
		}
		if _, err := client.ReadVariant(ctx, types, "M.v"); !errors.Is(err, client.ErrStaleTypes) {
			t.Error(err)
		}
	})
}

// The limits of a client are for a variable with everything in it. Each VARIANT alone fits.
func TestReadMembersLimits(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		const n = 8
		array := "ARRAY [1..8] OF " + adscodec.VariantType
		err := b.AddTypes(adscodec.DataType{Name: "INT", DataType: 2, Size: 2, Flags: adscodec.TypeFlagGUID, GUID: adscodec.GUID{1}}, adscodec.DataType{Name: adscodec.VariantType, DataType: 65, Size: 24},
			adscodec.DataType{Name: array, Type: adscodec.VariantType, DataType: 65, Size: n * 24, Dimensions: []adscodec.Dimension{{Lower: 1, Length: n}}},
			adscodec.DataType{Name: "ST_List", DataType: 65, Size: n * 24, Members: []adscodec.DataType{{Name: "list", Type: array, DataType: 65, Size: n * 24}}})
		if err = errors.Join(err, b.AddSymbol(server.Symbol{Name: "M.s", Type: "ST_List"})); err != nil {
			t.Fatal(err)
		}
		words := make([]any, 50)
		for i := range words {
			words[i] = int64(i)
		}
		value := adscodec.Variant{Type: "INT", Array: true, Value: words}
		list := make([]any, n)
		for i := range list {
			list[i] = value
			if err := b.SetVariant(fmt.Sprintf("M.s.list[%d]", i+1), value); err != nil {
				t.Fatal(err)
			}
		}
		if err := b.SetVariant("M.s.list", value); !errors.Is(err, server.ErrSymbol) {
			t.Errorf("an array is no VARIANT: %v", err)
		}
		ctx, all := t.Context(), 1+1+n+n*50 // the structure, the array, the VARIANTs and what is in them
		if v, err := client.ReadMembers(ctx, dial(t, b, client.WithLimits(client.Limits{TypeValues: all})), "M.s"); err != nil || !reflect.DeepEqual(v, map[string]any{"list": list}) {
			t.Errorf("%+v, %v", v, err)
		}
		d := dial(t, b, client.WithLimits(client.Limits{TypeValues: all - 1}))
		if v, err := client.ReadVariant(ctx, d, "M.s.list[8]"); err != nil || !reflect.DeepEqual(v, value) {
			t.Errorf("one alone: %+v, %v", v, err)
		}
		if _, err := client.ReadVariant(ctx, d, "M.s.list"); !errors.Is(err, adscodec.ErrMapping) {
			t.Errorf("an array is no VARIANT: %v", err)
		}
		if _, err := client.ReadMembers(ctx, d, "M.s"); !errors.Is(err, client.ErrLimit) {
			t.Errorf("all of them: %v", err)
		}
	})
}

// A VARIANT in a structure has a value of its own, under the name of the member. The .NET
// client reads it there.
func TestVariantInStructure(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		err := b.AddTypes(adscodec.DataType{Name: adscodec.VariantType, DataType: 65, Size: 24},
			adscodec.DataType{Name: "ST_Holds", DataType: 65, Size: 32, Members: []adscodec.DataType{
				{Name: "n", Type: "INT", DataType: 2, Size: 2}, {Name: "v", Type: adscodec.VariantType, DataType: 65, Offset: 8, Size: 24}}})
		text := adscodec.Variant{Type: "STRING(3)", Value: "abc"}
		if err = errors.Join(err, b.AddSymbol(server.Symbol{Name: "M.holds", Type: "ST_Holds", Writable: true}), b.AddSymbol(server.Symbol{Name: "M.fixed", Type: "ST_Holds"}), b.AddSymbol(server.Symbol{Name: "M.empty", Type: "ST_Holds"}),
			b.SetVariant("M.holds.v", text), b.SetVariant("M.fixed.v", text)); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"M.holds.n", "M.holds.none", "M.holds"} {
			if err := b.SetVariant(name, text); !errors.Is(err, server.ErrSymbol) {
				t.Errorf("%s: %v", name, err)
			}
		}
		ctx, d := t.Context(), dial(t, b)
		if v, err := client.ReadVariant(ctx, d, "M.holds.v"); err != nil || !reflect.DeepEqual(v, text) {
			t.Errorf("%+v, %v", v, err)
		}
		if _, err := client.Read[any](ctx, d, "M.holds"); !errors.Is(err, adscodec.ErrUnsupportedType) {
			t.Errorf("Read: %v", err)
		}
		if v, err := client.ReadMembers(ctx, d, "M.holds"); err != nil || !reflect.DeepEqual(v, map[string]any{"n": int64(0), "v": text}) {
			t.Errorf("%+v, %v", v, err)
		}
		if _, err := client.ReadMembers(ctx, d, "M.empty"); !errors.Is(err, adscodec.CodeSymbolNotFound) {
			t.Errorf("a VARIANT without a value: %v", err)
		}
		if _, err := client.ReadMembers(ctx, d, "M.none"); !errors.Is(err, adscodec.CodeSymbolNotFound) {
			t.Errorf("no symbol: %v", err)
		}
		for _, from := range []*client.Device{d, dial(t, b)} { // the types are known, or not
			if _, err := client.ReadMembers(ended(ctx), from, "M.holds"); !errors.Is(err, context.Canceled) {
				t.Errorf("an ended context: %v", err)
			}
		}
		if err := b.HandleSymbol("M.busy", "ST_Holds", func(context.Context, server.Request) ([]byte, error) { return nil, adscodec.CodeBusy }, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := client.ReadMembers(ctx, dial(t, b), "M.busy"); !errors.Is(err, adscodec.CodeBusy) {
			t.Errorf("the bytes cannot be read: %v", err)
		}
		other := adscodec.Variant{Type: "STRING(5)", Value: "other"}
		if err := client.WriteVariant(ctx, d, "M.holds.v", other); err != nil {
			t.Error(err)
		}
		if v, err := b.Variant("M.holds.v"); err != nil || !reflect.DeepEqual(v, other) {
			t.Errorf("%+v, %v", v, err)
		}
		if err := client.WriteVariant(ctx, d, "M.fixed.v", other); !errors.Is(err, adscodec.CodeInvalidAccess) {
			t.Errorf("read-only: %v", err)
		}
	})
}
