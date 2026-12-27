// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

type motor struct {
	State int16
	Speed float32
	Name  string
}

// plant gives the server structures, an array and a variable that cannot be written.
func plant(t *testing.T, b *bench) {
	t.Helper()
	if err := b.AddTypes(
		adscodec.DataType{Name: "E_State", Type: "INT", DataType: 2, Size: 2, Enum: []adscodec.EnumValue{{Name: "Off", Value: 0}, {Name: "On", Value: 1}}},
		adscodec.DataType{Name: "ST_Motor", DataType: 65, Size: 16, Members: []adscodec.DataType{
			{Name: "state", Type: "E_State", DataType: 2, Size: 2}, {Name: "speed", Type: "REAL", DataType: 4, Offset: 4, Size: 4}, {Name: "name", Type: "STRING(7)", DataType: 30, Offset: 8, Size: 8}}},
		adscodec.DataType{Name: "ARRAY [1..600] OF INT", Type: "INT", DataType: 2, Size: 1200, Dimensions: []adscodec.Dimension{{Lower: 1, Length: 600}}},
	); err != nil {
		t.Fatal(err)
	}
	for _, s := range []server.Symbol{{Name: "P.a", Type: "ST_Motor", Writable: true}, {Name: "P.b", Type: "ST_Motor", Writable: true}, {Name: "P.fixed", Type: "INT"}, {Name: "P.list", Type: "ARRAY [1..600] OF INT", Writable: true}} {
		if err := b.AddSymbol(s); err != nil {
			t.Fatal(err)
		}
	}
}

func items(t *testing.T, err error, want ...error) {
	t.Helper()
	got, ok := errors.AsType[*client.ItemsError](err)
	if !ok || len(got.Errors) != len(want) {
		t.Fatalf("%v, want %d errors", err, len(want))
	}
	for i := range want {
		if !errors.Is(got.Errors[i], want[i]) || want[i] == nil && got.Errors[i] != nil {
			t.Errorf("%d: %v, want %v", i, got.Errors[i], want[i])
		}
	}
}

func TestGoTypes(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		plant(t, b)
		d, ctx := dial(t, b), t.Context()
		want := motor{1, 1.5, "one"}
		// Without types: each call reads what it needs.
		if err := client.Write(ctx, d, "P.a", want); err != nil {
			t.Fatal(err)
		}
		if v, err := client.Read[motor](ctx, d, "P.a"); err != nil || v != want {
			t.Error(v, err)
		}
		if v, err := client.Read[float32](ctx, d, "P.a.speed"); err != nil || v != 1.5 {
			t.Error(v, err)
		}
		if _, err := client.Read[int32](ctx, d, "P.a.speed"); !errors.Is(err, adscodec.ErrMapping) || !errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
		if err := client.Write(ctx, d, "P.a.speed", 1.0); err != nil {
			t.Error(err)
		}
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Read[struct{ State int16 }](ctx, types, "P.a"); !errors.Is(err, adscodec.ErrMapping) {
			t.Error(err)
		}
		type part struct {
			_     struct{} `ads:",partial"`
			State int16
		}
		v, err := client.Open[part](ctx, types, "P.a")
		if err != nil {
			t.Fatal(err)
		}
		if got, err := v.Read(ctx); err != nil || got.State != 1 {
			t.Error(got, err)
		}
		for _, err := range []error{v.Writable(), v.Write(ctx, part{}), client.WriteAll(ctx, v.With(part{}))} {
			if !errors.Is(err, adscodec.ErrMapping) || !errors.Is(err, client.ErrNotSent) {
				t.Error(err)
			}
		}
		if err := v.Close(ctx); err != nil {
			t.Error(err)
		}
		if whole, err := client.Open[motor](ctx, types, "P.a"); err != nil || whole.Writable() != nil || whole.Close(ctx) != nil {
			t.Error(err)
		}
		// One request for a handle with its type.
		h, err := d.OpenHandle(ctx, "P.a")
		if err != nil || h.Symbol().Type != "ST_Motor" || h.Symbol().Size != 16 {
			t.Fatal(h, err)
		}
		if got, err := h.Read(ctx); err != nil || len(got) != 16 || h.Close(ctx) != nil {
			t.Error(got, err)
		}
		_, err = d.OpenHandle(ctx, "P.none")
		code(t, "no symbol", err, adscodec.CodeSymbolNotFound)
		if _, err := d.OpenHandle(ctx, ""); !errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
	})
}

func TestMany(t *testing.T) { testMany(t) }

// Without sum commands the result is the same.
func TestManySingle(t *testing.T) { testMany(t, client.WithSingleRequests()) }

func testMany(t *testing.T, opts ...client.Option) {
	run(t, nil, func(t *testing.T, b *bench) {
		plant(t, b)
		d, ctx := dial(t, b, opts...), t.Context()
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		// Some members of a structure, without the others, and with different types.
		names := []string{"P.a.speed", "P.a.name", "P.b.state"}
		if err := client.WriteMany(ctx, types, names, []any{2.5, "abc", "On"}); err != nil {
			t.Fatal(err)
		}
		for _, from := range []client.Source{types, d} {
			if v, err := client.ReadMany[any](ctx, from, names); err != nil || !reflect.DeepEqual(v, []any{2.5, "abc", int64(1)}) {
				t.Error(v, err)
			}
			if v, err := client.ReadMany[motor](ctx, from, []string{"P.a", "P.b"}); err != nil || !slices.Equal(v, []motor{{0, 2.5, "abc"}, {1, 0, ""}}) {
				t.Error(v, err)
			}
		}
		// Each has its own error.
		v, err := client.ReadMany[float64](ctx, types, []string{"P.a.speed", "P.none", "P.a.name", "P.b.speed"})
		items(t, err, nil, adscodec.CodeSymbolNotFound, adscodec.ErrMapping, nil)
		if !slices.Equal(v, []float64{2.5, 0, 0, 0}) {
			t.Error(v)
		}
		if got := err.Error(); !strings.HasPrefix(got, `2 of 4 variables failed, the first with: symbol "P.none": `) {
			t.Error(got)
		}
		// Nothing is written when one cannot be, before it is asked for.
		for _, c := range []struct {
			names  []string
			values []any
			err    error
		}{
			{[]string{"P.a.speed", "P.none"}, []any{9.0, 1}, adscodec.CodeSymbolNotFound},
			{[]string{"P.a.speed", "P.b.state"}, []any{9.0, "No"}, adscodec.ErrValue},
			{[]string{"P.a.speed"}, nil, client.ErrNotSent},
		} {
			if err := client.WriteMany(ctx, types, c.names, c.values); !errors.Is(err, c.err) || !errors.Is(err, client.ErrNotSent) {
				t.Error(err)
			}
		}
		// The device refuses one, and writes the others.
		err = client.WriteMany(ctx, types, []string{"P.fixed", "P.a.speed"}, []any{1, 3.5})
		items(t, err, adscodec.CodeInvalidAccess, nil)
		if errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
		// A part of an array, more than one command has.
		list := client.Elements("P.list", 1, 600)
		if err := client.WriteMany(ctx, types, list, make([]int16, 600)); !errors.Is(err, client.ErrLimit) || !errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
		if err := client.WriteMany(ctx, types, list[1:4], []int16{2, 3, 4}); err != nil {
			t.Error(err)
		}
		if v, err := client.ReadMany[int16](ctx, types, list); err != nil || len(v) != 600 || !slices.Equal(v[:5], []int16{0, 2, 3, 4, 0}) {
			t.Error(v, err)
		}
		for _, err := range []error{client.WriteMany[any](ctx, types, nil, nil), client.ReadAll(ctx), client.WriteAll(ctx)} {
			if err != nil {
				t.Error(err)
			}
		}
		if len(client.Elements("a", 2, 1)) != 0 {
			t.Error("elements of nothing")
		}
	})
}

// Open variables of different types are read and written together.
func TestAll(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		plant(t, b)
		d, ctx := dial(t, b), t.Context()
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		a, err := client.Open[motor](ctx, types, "P.a")
		if err != nil {
			t.Fatal(err)
		}
		list, err := client.Open[[]int16](ctx, types, "P.list")
		if err != nil {
			t.Fatal(err)
		}
		value := make([]int16, 600)
		value[599] = 7
		if err := client.WriteAll(ctx, a.With(motor{Speed: 4}), list.With(value)); err != nil {
			t.Fatal(err)
		}
		var m motor
		var l []int16
		read := []client.ReadItem{a.Into(&m), list.Into(&l)}
		if err := client.ReadAll(ctx, read...); err != nil || m.Speed != 4 || !slices.Equal(l, value) {
			t.Error(m, l, err)
		}
		other, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		foreign, err := client.Open[motor](ctx, other, "P.a")
		if err != nil {
			t.Fatal(err)
		}
		for _, err := range []error{client.ReadAll(ctx, a.Into(&m), foreign.Into(&m)), client.WriteAll(ctx, a.With(m), foreign.With(m)), client.ReadAll(ctx, client.ReadItem{}), client.WriteAll(ctx, client.WriteItem{})} {
			if !errors.Is(err, client.ErrNotSent) {
				t.Error(err)
			}
		}
		some, err := client.OpenMany[motor](ctx, types, []string{"P.a", "P.none", "P.b"})
		items(t, err, nil, adscodec.CodeSymbolNotFound, nil)
		if some[0] == nil || some[1] != nil || some[2] == nil {
			t.Fatal(some)
		}
		if err := client.CloseMany(ctx, some); err != nil {
			t.Error(err)
		}
		if err := client.ReadAll(ctx, some[0].Into(&m)); !errors.Is(err, client.ErrHandleClosed) {
			t.Error(err)
		}
		if vars, err := client.OpenMany[any](ctx, types, []string{"P.none"}); len(vars) != 1 || vars[0] != nil || err == nil {
			t.Error(vars, err)
		}
		if err := client.CloseMany(ctx, []*client.Variable[motor]{nil}); err != nil {
			t.Error(err)
		}
		// The program changes: no value, and nothing is written.
		if err := b.AddTypes(adscodec.DataType{Name: "T_New", Type: "INT", DataType: 2, Size: 2}); err != nil {
			t.Fatal(err)
		}
		m = motor{Name: "kept"}
		if err := client.ReadAll(ctx, read...); !errors.Is(err, client.ErrStaleTypes) || m.Name != "kept" {
			t.Error(m, err)
		}
		for _, err := range []error{client.WriteAll(ctx, a.With(m)), client.ReadAll(ctx, read...)} {
			if !errors.Is(err, client.ErrStaleTypes) || !errors.Is(err, client.ErrNotSent) {
				t.Error(err)
			}
		}
		if _, err := client.OpenMany[any](ctx, types, []string{"P.a"}); !errors.Is(err, client.ErrStaleTypes) {
			t.Error(err)
		}
		if _, err := types.Find(ctx, "**"); !errors.Is(err, client.ErrStaleTypes) {
			t.Error(err)
		}
	})
}

// countdown is a context that ends after it was asked a number of times.
type countdown struct {
	context.Context
	left *int
}

func (c countdown) Err() error {
	if *c.left--; *c.left < 0 {
		return context.Canceled
	}
	return nil
}

func TestFind(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		plant(t, b)
		d, ctx := dial(t, b, client.WithLimits(client.Limits{Symbols: 100})), t.Context()
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		found, err := types.Find(ctx, "P.*.speed")
		if err != nil || len(found) != 2 || found[1].Name != "P.b.speed" {
			t.Fatal(found, err)
		}
		// The address is that of the member.
		if err := client.Write(ctx, types, "P.b.speed", 8.0); err != nil {
			t.Fatal(err)
		}
		if got, err := d.Read(ctx, found[1].Group, found[1].Offset, 4); err != nil || got[3] != 0x41 {
			t.Errorf("%x, %v", got, err)
		}
		if _, err := types.Find(ctx, "P.list[*]"); !errors.Is(err, client.ErrLimit) {
			t.Error(err)
		}
		// The caller can stop a search that has begun.
		stopped := false
		for n := 0; ; n++ {
			left := n
			_, err := types.Find(countdown{ctx, &left}, "**.none")
			if err == nil {
				break
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			stopped = stopped || strings.HasPrefix(err.Error(), `find "**.none": `)
		}
		if !stopped {
			t.Error("the search went on")
		}
	})
	run(t, nil, func(t *testing.T, b *bench) {
		plant(t, b)
		d := dial(t, b, client.WithLimits(client.Limits{TypeValues: 500}))
		types, err := d.Types(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := types.Find(t.Context(), "P.list[*].none"); !errors.Is(err, client.ErrLimit) || !errors.Is(err, adscodec.ErrTypeLimit) {
			t.Error(err)
		}
	})
}

func TestTypedSubscription(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		plant(t, b)
		d, ctx := dial(t, b), t.Context()
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		v, err := client.Open[motor](ctx, types, "P.a")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := v.Subscribe(ctx, client.SubscribeRequest{}, nil); !errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
		got := make(chan client.TypedSample[motor], 10)
		if _, err := v.Subscribe(ctx, client.SubscribeRequest{}, func(s client.TypedSample[motor]) { got <- s }); err != nil {
			t.Fatal(err)
		}
		if s := <-got; s.Err != nil || s.Value != (motor{}) || s.Time.IsZero() {
			t.Errorf("%+v", s)
		}
		if err := v.Write(ctx, motor{Name: "new"}); err != nil {
			t.Fatal(err)
		}
		if s := <-got; s.Err != nil || s.Value.Name != "new" {
			t.Errorf("%+v", s)
		}
		// The rest is from a program that is known to be another one.
		if err := b.AddTypes(adscodec.DataType{Name: "T_New", Type: "INT", DataType: 2, Size: 2}); err != nil {
			t.Fatal(err)
		}
		if err := v.Check(ctx); !errors.Is(err, client.ErrStaleTypes) {
			t.Error(err)
		}
		if err := client.Write(ctx, d, "P.a", motor{Name: "last"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if s := <-got; !errors.Is(s.Err, client.ErrStaleTypes) || s.Value.Name != "" {
			t.Errorf("%+v", s)
		}
	})
}

// A few requests do for many names.
func TestManyRequests(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		plant(t, b)
		for i := range 1000 {
			if err := b.AddSymbol(server.Symbol{Name: fmt.Sprintf("Q.n%d", i), Type: "ST_Motor", Writable: true}); err != nil {
				t.Fatal(err)
			}
		}
		d, ctx := dial(t, b, client.WithLimits(client.Limits{Handles: 2000})), context.WithoutCancel(t.Context())
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, 1000)
		for i := range names {
			names[i] = fmt.Sprintf("Q.n%d.speed", i)
		}
		before := b.Stats()
		if v, err := client.ReadMany[float32](ctx, types, names); err != nil || len(v) != 1000 {
			t.Fatal(err)
		}
		if n := b.Stats().Requests - before.Requests; n > 20 { // 18: two for each 500 names, twice, and the revision
			t.Errorf("%d requests", n)
		}
	})
}
