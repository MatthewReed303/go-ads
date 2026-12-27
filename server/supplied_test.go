// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// A property, and the element that stands for all samples of an array, have no bytes in
// the memory. The .NET client reads and writes both by name, or by a handle.
func TestHandleSymbol(t *testing.T) {
	run(t, []server.Option{server.WithLimits(server.Limits{FrameData: 64 << 10})}, func(t *testing.T, b *bench) {
		samples := adscodec.DataType{Name: "ARRAY [0..3] OF INT", Type: "INT", DataType: 2, Size: 8, Flags: adscodec.TypeFlagOversampling, Dimensions: []adscodec.Dimension{{Length: 4}}}
		if err := b.AddTypes(samples, adscodec.DataType{Name: "FB_Pump", DataType: 65, Size: 8, Members: []adscodec.DataType{
			{Name: "x", Type: "INT", DataType: 2, Size: 2}, {Name: "Speed", Type: "INT", DataType: 2, Offset: adscodec.OffsetNone, Size: 2, Flags: adscodec.TypeFlagProperty}}}); err != nil {
			t.Fatal(err)
		}
		for _, s := range []server.Symbol{{Name: "M.pump", Type: "FB_Pump"}, {Name: "M.in", Type: samples.Name, Data: []byte{1, 0, 2, 0, 3, 0, 4, 0}}} {
			if err := b.AddSymbol(s); err != nil {
				t.Fatal(err)
			}
		}
		speed, short := []byte{5, 0}, false
		read := func(_ context.Context, r server.Request) ([]byte, error) {
			if r.ReadLength < 1 {
				t.Error(r)
			}
			if short {
				return speed[:1], nil
			}
			return speed, nil
		}
		change := func(_ context.Context, r server.Request) ([]byte, error) { speed = r.Data; return nil, nil }
		if err := errors.Join(b.HandleSymbol("M.pump.Speed", "INT", read, change), b.HandleSymbol("M.in[T4]", "INT", read, nil), b.HandleSymbol("M.out", "INT", nil, change)); err != nil {
			t.Fatal(err)
		}
		d, ctx := dial(t, b), t.Context()
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := client.Write(ctx, types, "M.pump.speed", 7); err != nil {
			t.Error(err)
		}
		for _, from := range []client.Source{d, types} {
			for _, name := range []string{"M.pump.Speed", "M.in[T4]"} {
				if v, err := client.Read[int](ctx, from, name); err != nil || v != 7 {
					t.Errorf("%s: %d, %v", name, v, err)
				}
			}
		}
		if v, err := client.Read[[]int](ctx, types, "M.in"); err != nil || !reflect.DeepEqual(v, []int{1, 2, 3, 4}) {
			t.Error(v, err)
		}
		if v, err := d.ReadByName(ctx, "M.pump.speed", 2); err != nil || !reflect.DeepEqual(v, []byte{7, 0}) {
			t.Error(v, err)
		}
		if v, err := d.ReadByName(ctx, "M.pump.speed", 1); err != nil || !reflect.DeepEqual(v, []byte{7}) {
			t.Error(v, err)
		}
		names := []string{"M.pump.Speed", "M.in[1]", "M.in[T4]"}
		if v, err := client.ReadMany[int](ctx, types, names); err != nil || !reflect.DeepEqual(v, []int{7, 2, 7}) {
			t.Error(v, err)
		}
		if err := client.WriteMany(ctx, types, names[:1], []int{8}); err != nil || speed[0] != 8 {
			t.Error(speed, err)
		}
		// By name in a sum command: a read, which is no change.
		synctest.Wait()
		before := len(b.kinds())
		sum, err := d.SumReadWrite(ctx, []adscodec.ReadWriteRequest{
			{Group: adscodec.GroupValueByName, ReadLength: 2, Data: []byte("M.pump.speed\x00")}, {Group: adscodec.GroupValueByName, ReadLength: 2, Data: []byte("M.out\x00")}})
		if err != nil || !reflect.DeepEqual(sum[0].Data, []byte{8, 0}) || !errors.Is(sum[1].Err(), adscodec.CodeInvalidAccess) {
			t.Error(sum, err)
		}
		if synctest.Wait(); len(b.kinds()) != before {
			t.Error(b.kinds()[before:])
		}

		s, err := d.Symbol(ctx, "m.pump.speed")
		if err != nil || s.Group != adscodec.GroupProperty || s.Size != 2 || s.Name != "M.pump.Speed" {
			t.Error(s, err)
		}
		code(t, "a write without a handler", client.Write(ctx, d, "M.in[T4]", 1), adscodec.CodeInvalidAccess)
		_, err = client.Read[int](ctx, d, "M.out")
		code(t, "a read without a handler", err, adscodec.CodeInvalidAccess)
		_, err = d.Read(ctx, adscodec.GroupProperty, 0, 2)
		code(t, "by address", err, adscodec.CodeInvalidIndexGroup)
		h, err := d.OpenHandle(ctx, "M.pump.speed")
		if err != nil {
			t.Fatal(err)
		}
		_, err = h.Subscribe(ctx, client.SubscribeRequest{Mode: adscodec.TransOnChange}, func(client.Sample) {})
		code(t, "a subscription", err, adscodec.CodeSymbolNotFound)
		code(t, "another size", h.Write(ctx, []byte{1}), adscodec.CodeInvalidSize)
		short = true
		_, err = h.Read(ctx)
		code(t, "a wrong handler", err, adscodec.CodeDeviceError)
		short = false
		if err := b.HandleSymbol("M.pump.Speed", "", nil, nil); err != nil {
			t.Error(err)
		}
		if _, err := h.Read(ctx); err != nil {
			t.Error("an open handle:", err)
		}
		_, err = d.Symbol(ctx, "M.pump.speed")
		code(t, "removed", err, adscodec.CodeSymbolNotFound)

		if err := b.AddTypes(adscodec.DataType{Name: "T_Later", Type: "INT", DataType: 2, Size: 2}); err != nil {
			t.Error(err)
		}
		for name, err := range map[string]error{
			"no name": b.HandleSymbol("", "INT", read, nil), "a method": b.HandleSymbol("a#b", "INT", read, nil), "a member": b.HandleSymbol("M.pump.x", "INT", read, nil),
			"no such type": b.HandleSymbol("M.a", "T_None", read, nil), "too large": b.HandleSymbol("M.a", "STRING(40000)", read, nil),
			"no text": b.HandleSymbol("M.\u4e16", "INT", read, nil), "taken": b.AddSymbol(server.Symbol{Name: "M.OUT", Type: "INT"}),
			"another type of a symbol": b.AddTypes(adscodec.DataType{Name: "INT", Type: "DINT", DataType: 3, Size: 4}),
		} {
			if err == nil {
				t.Errorf("%s: no error", name)
			}
		}
	})
}

// The type of an array whose length another variable has says that there is one element.
func TestSizedElements(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		at := func(name string) []adscodec.Attribute {
			return []adscodec.Attribute{{Name: "tcArrayLengthIs", Value: name}}
		}
		one := adscodec.DataType{Name: "ARRAY [1..1] OF INT", Type: "INT", DataType: 2, Size: 2, Dimensions: []adscodec.Dimension{{Lower: 1, Length: 1}}}
		two := adscodec.DataType{Name: "ARRAY [0..0,0..0] OF INT", Type: "INT", DataType: 2, Size: 2, Dimensions: []adscodec.Dimension{{Length: 1}, {Length: 1}}}
		if err := b.AddTypes(one, two, adscodec.DataType{Name: "ST_List", DataType: 65, Size: 24, Members: []adscodec.DataType{
			{Name: "n", Type: "INT", DataType: 2, Size: 2},
			{Name: "items", Type: "POINTER TO " + one.Name, DataType: 65, Offset: 8, Size: 8, Attributes: at("n")},
			{Name: "inside", Type: one.Name, DataType: 2, Offset: 16, Size: 2, Flags: adscodec.TypeFlagAnySize, Attributes: at("n")},
			{Name: "grid", Type: two.Name, DataType: 2, Offset: 18, Size: 2, Attributes: at("n")},
			{Name: "lost", Type: one.Name, DataType: 2, Offset: 20, Size: 2, Attributes: at("none")},
			{Name: "nowhere", Type: "POINTER TO INT", DataType: 65, Offset: 0, Size: 8, Attributes: at("n")},
		}}); err != nil {
			t.Fatal(err)
		}
		for _, s := range []server.Symbol{{Name: "M.list", Type: "ST_List", Writable: true}, {Name: "M.list.items^", Type: one.Name, Data: []byte{1, 0}, Writable: true},
			{Name: "M.list.items^[2]", Type: "INT", Data: []byte{2, 0}, Writable: true}, {Name: "M.n", Type: "INT"}} {
			if err := b.AddSymbol(s); err != nil {
				t.Fatal(err)
			}
		}
		if err := b.SetValue("M.list.n", []byte{2, 0}); err != nil {
			t.Fatal(err)
		}
		d, ctx := dial(t, b, client.WithLimits(client.Limits{TypeValues: 1000})), t.Context()
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		names, err := client.SizedElements(ctx, types, "M.list.items")
		if err != nil || !reflect.DeepEqual(names, []string{"M.list.items^[1]", "M.list.items^[2]"}) {
			t.Fatal(names, err)
		}
		if v, err := client.ReadMany[int](ctx, types, names); err != nil || !reflect.DeepEqual(v, []int{1, 2}) {
			t.Error(v, err)
		}
		if names, err := client.SizedElements(ctx, d, "M.list.inside"); err != nil || !reflect.DeepEqual(names, []string{"M.list.inside[1]", "M.list.inside[2]"}) {
			t.Error(names, err)
		}
		for name, want := range map[string]error{"M.n": adscodec.ErrMapping, "M.list.n": adscodec.ErrMapping, "M.list.grid": adscodec.ErrMapping, "M.list.lost": adscodec.CodeSymbolNotFound, "M.list.nowhere": adscodec.CodeSymbolNotFound, "M.none": adscodec.CodeSymbolNotFound} {
			if names, err := client.SizedElements(ctx, types, name); !errors.Is(err, want) || names != nil {
				t.Errorf("%s: %v, %v", name, names, err)
			}
		}
		for _, n := range [][]byte{{255, 255}, {0xE9, 3}} { // -1 and 1001
			if err := b.SetValue("M.list.n", n); err != nil {
				t.Fatal(err)
			}
			if _, err := client.SizedElements(ctx, types, "M.list.items"); !errors.Is(err, client.ErrLimit) {
				t.Errorf("%v: %v", n, err)
			}
		}
		if _, err := client.SizedElements(ended(ctx), d, "M.list.items"); !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
}
