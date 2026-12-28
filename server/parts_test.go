// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

func ended(ctx context.Context) context.Context {
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	return ctx
}

// Members of a function block, a union, a pointer and what is behind it.
func TestWriteParts(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		block := adscodec.DataType{Name: "FB_Axis", DataType: 65, Size: 24, Flags: adscodec.TypeFlagMethods, Methods: []adscodec.Method{}, Members: []adscodec.DataType{
			{Name: "speed", Type: "LREAL", DataType: 5, Offset: 8, Size: 8}, {Name: "raw", Type: "U_Raw", DataType: 65, Offset: 16, Size: 4}, {Name: "count", Type: "DINT", DataType: 3, Offset: 20, Size: 4}}}
		if err := b.AddTypes(block,
			adscodec.DataType{Name: "U_Raw", DataType: 65, Size: 4, Members: []adscodec.DataType{{Name: "all", Type: "DWORD", DataType: 19, Size: 4}, {Name: "low", Type: "WORD", DataType: 18, Size: 2}}},
			adscodec.DataType{Name: "POINTER TO DINT", DataType: 65, Size: 8, Flags: 1 << 23},
		); err != nil {
			t.Fatal(err)
		}
		for _, s := range []server.Symbol{{Name: "P.axis", Type: "FB_Axis", Writable: true}, {Name: "P.raw", Type: "U_Raw", Writable: true}, {Name: "P.p", Type: "POINTER TO DINT", Writable: true}, {Name: "P.p^", Type: "DINT", Writable: true}} {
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
			value := map[string]any{"speed": 1.5, "raw": map[string]any{"low": 7}}
			if err := client.Write[any](ctx, from, "P.axis", value); !errors.Is(err, adscodec.ErrUnsupportedType) || !errors.Is(err, client.ErrNotSent) {
				t.Error(err)
			}
			if err := client.WriteMembers(ctx, from, "P.axis", value); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{"speed": 1.5, "count": int64(0), "raw": map[string]any{"all": uint64(7), "low": uint64(7)}}
			if got, err := client.Read[any](ctx, from, "P.axis"); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("%v, %v", got, err)
			}
			if err := client.Write[any](ctx, from, "P.raw", map[string]any{"all": 0x10002}); err != nil {
				t.Error(err)
			}
			if got, err := client.Read[any](ctx, from, "P.raw"); err != nil || !reflect.DeepEqual(got, map[string]any{"all": uint64(0x10002), "low": uint64(2)}) {
				t.Errorf("%v, %v", got, err)
			}

			if err := client.Write[any](ctx, from, "P.p", 5); !errors.Is(err, adscodec.ErrUnsupportedType) {
				t.Error(err)
			}
			if err := client.WritePointer(ctx, from, "P.p", 0x1122334455667788); err != nil {
				t.Error(err)
			}
			if got, err := client.Read[uint64](ctx, from, "P.p"); err != nil || got != 0x1122334455667788 {
				t.Errorf("%x, %v", got, err)
			}
			if err := client.Write[int32](ctx, from, "P.p^", -3); err != nil {
				t.Error(err)
			}
			if got, err := client.Read[any](ctx, from, "P.p^"); err != nil || got != int64(-3) {
				t.Errorf("%v, %v", got, err)
			}

			for name, err := range map[string]error{
				"no such member":   client.WriteMembers(ctx, from, "P.axis", map[string]any{"count": 9, "x": 1}),
				"no such symbol":   client.WriteMembers(ctx, from, "P.none", map[string]any{"count": 9}),
				"a wrong value":    client.WriteMembers(ctx, from, "P.axis", map[string]any{"count": 9, "speed": "x"}),
				"address, not one": client.WritePointer(ctx, from, "P.p^", 1),
				"address, unknown": client.WritePointer(ctx, from, "P.none", 1),
			} {
				if !errors.Is(err, client.ErrNotSent) {
					t.Errorf("%s: %v", name, err)
				}
			}
			if err := client.WriteMembers(ctx, from, "P.axis", map[string]any{}); err != nil {
				t.Error(err)
			}
		}
		if got, err := client.Read[int32](ctx, types, "P.axis.count"); err != nil || got != 0 {
			t.Error(got, err)
		}
		elementary, err := d.ElementaryTypes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := client.WriteMembers(ctx, elementary, "P.axis", map[string]any{"count": 1}); !errors.Is(err, client.ErrNotSent) || !errors.Is(err, adscodec.ErrUnsupportedType) {
			t.Error(err)
		}
		// A pointer whose type is not in the table.
		if got, err := client.Read[uint64](ctx, elementary, "P.p"); err != nil || got != 0x1122334455667788 {
			t.Errorf("%x, %v", got, err)
		}
		if err := client.WriteMembers(ended(ctx), d, "P.axis", map[string]any{"count": 1}); err == nil {
			t.Error("written without a connection")
		}
	})
}

// TestReference has a reference as TwinCAT answers for it, which the tests of ads-client rely
// on: its name has the type, the size and the bytes of the variable that it refers to.
func TestReference(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		if err := b.AddTypes(adscodec.DataType{Name: "ST_Point", DataType: 65, Size: 4, Members: []adscodec.DataType{
			{Name: "x", Type: "INT", DataType: 2, Size: 2}, {Name: "y", Type: "INT", DataType: 2, Size: 2, Offset: 2}}}); err != nil {
			t.Fatal(err)
		}
		if err := b.AddSymbol(server.Symbol{Name: "Main.point", Type: "ST_Point"}); err != nil {
			t.Fatal(err)
		}
		if err := b.HandleSymbol("Main.ref", "ST_Point", func(context.Context, server.Request) ([]byte, error) { return b.Value("Main.point") },
			func(_ context.Context, r server.Request) ([]byte, error) {
				return nil, b.SetValue("Main.point", r.Data)
			}); err != nil {
			t.Fatal(err)
		}
		type point struct{ X, Y int16 }
		d, ctx := dial(t, b), t.Context()
		if err := client.Write(ctx, d, "Main.ref", point{3, -4}); err != nil {
			t.Error(err)
		}
		for _, name := range []string{"Main.ref", "Main.point"} {
			if got, err := client.Read[point](ctx, d, name); err != nil || got != (point{3, -4}) {
				t.Errorf("%s: %+v, %v", name, got, err)
			}
		}
		if err := client.WritePointer(ctx, d, "Main.ref", 1); !errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
	})
}
