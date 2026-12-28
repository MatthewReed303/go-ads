// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
	"github.com/otfabric/go-ads/tmc"
)

const whole = 65 // the data type of a structure

// sharedTypes has every way in which a name can go from a symbol to a part of it.
func sharedTypes() []adscodec.DataType {
	return []adscodec.DataType{
		{Name: "ST_Axis", DataType: whole, Size: 8, Members: []adscodec.DataType{
			{Name: "speed", Type: "INT", DataType: 2, Size: 2}, {Name: "count", Type: "DINT", DataType: 3, Size: 4, Offset: 4}}},
		{Name: "ARRAY [1..3] OF ST_Axis", Type: "ST_Axis", DataType: whole, Size: 24, Dimensions: []adscodec.Dimension{{Lower: 1, Length: 3}}},
		{Name: "U_Raw", DataType: whole, Size: 4, Members: []adscodec.DataType{
			{Name: "whole", Type: "DINT", DataType: 3, Size: 4}, {Name: "low", Type: "INT", DataType: 2, Size: 2}}},
		{Name: "FB_Line", DataType: whole, Size: 48, Members: []adscodec.DataType{
			{Name: "axes", Type: "ARRAY [1..3] OF ST_Axis", DataType: whole, Size: 24, Offset: 4},
			{Name: "raw", Type: "U_Raw", DataType: whole, Size: 4, Offset: 28},
			{Name: "b0", Type: "BIT", DataType: 33, Size: 1, Offset: 256, Flags: adscodec.TypeFlagBitValues},
			{Name: "b3", Type: "BIT", DataType: 33, Size: 1, Offset: 259, Flags: adscodec.TypeFlagBitValues},
			{Name: "wide", Type: "BIT", DataType: 33, Size: 3, Offset: 264, Flags: adscodec.TypeFlagBitValues},
			{Name: "p", Type: "POINTER TO ST_Axis", DataType: whole, Size: 8, Offset: 40},
			{Name: "hollow", Type: "ST_Hollow", DataType: whole, Offset: 40},
			{Name: "common", Type: "INT", DataType: 2, Size: 2, Flags: adscodec.TypeFlagStatic, Offset: adscodec.OffsetNone}}},
	}
}

func named(name, typ string, size uint32, flags ...uint32) adscodec.Symbol {
	v := adscodec.Symbol{Name: name, Type: typ, Size: size}
	for _, f := range flags {
		v.Flags |= f
	}
	return v
}

func line() []adscodec.Symbol {
	return []adscodec.Symbol{
		named("Main.line", "FB_Line", 48), named("Main.other", "INT", 2),
		named("MAIN.line.axes", "array [1..3] OF ST_Axis", 24), named("Main.line.axes[2]", "ST_Axis", 8), named("Main.line.axes[2].count", "DINT", 4),
		named("Main.line.raw.low", "INT", 2), named("Main.line.b0", "BIT", 1), named("Main.line.b3", "BIT", 1),
		named("Main.line.common", "INT", 2), named("Main.line.p^", "ST_Axis", 8), named("Main.line.p^.speed", "INT", 2),
	}
}

func set(t *testing.T, b *bench, name string, data ...byte) {
	t.Helper()
	if err := b.SetValue(name, data); err != nil {
		t.Error(name, err)
	}
}

func holds(t *testing.T, b *bench, name string, want ...byte) {
	t.Helper()
	if got, err := b.Value(name); err != nil || !bytes.Equal(got, want) {
		t.Errorf("%s: % x, %v, want % x", name, got, err, want)
	}
}

// TestSharedStorage has names for the same bytes, in the order of the declaration, the other
// way round, and one after the other.
func TestSharedStorage(t *testing.T) {
	backwards := line()
	slices.Reverse(backwards)
	for order, add := range map[string]func(*bench) error{
		"in order":  func(b *bench) error { return b.AddSymbols(line(), true) },
		"backwards": func(b *bench) error { return b.AddSymbols(backwards, true) },
		"one by one": func(b *bench) error {
			for _, v := range line() {
				if err := b.AddSymbol(server.Symbol{Name: v.Name, Type: v.Type, Size: int(v.Size), Writable: true}); err != nil {
					return err
				}
			}
			return nil
		},
		// The one in the middle comes when the inner one is a part of the outer one already.
		"middle last": func(b *bench) error {
			list := line()
			last := list[2:4]
			return errors.Join(b.AddSymbols(slices.Concat(list[:2], list[4:]), true), b.AddSymbols(last, true))
		},
	} {
		t.Run(order, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := empty(t)
				if err := errors.Join(b.AddTypes(sharedTypes()...), add(b)); err != nil {
					t.Fatal(err)
				}
				d, ctx := dial(t, b), t.Context()
				// By a client, on either side.
				if err := client.Write[int32](ctx, d, "Main.line.axes[2].count", 7); err != nil {
					t.Fatal(err)
				}
				holds(t, b, "Main.line.axes[2]", 0, 0, 0, 0, 7, 0, 0, 0)
				holds(t, b, "Main.line.axes", 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 7, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)
				set(t, b, "Main.line.axes[2]", 1, 0, 0, 0, 9, 0, 0, 0)
				if v, err := client.Read[int32](ctx, d, "main.LINE.axes[2].count"); err != nil || v != 9 {
					t.Error(v, err)
				}
				holds(t, b, "Main.line.axes[2].speed", 1, 0) // not a symbol of its own
				// Both members of a union.
				set(t, b, "Main.line.raw.whole", 1, 2, 3, 4)
				holds(t, b, "Main.line.raw.low", 1, 2)
				// Two bits of one byte.
				set(t, b, "Main.line.b3", 1)
				holds(t, b, "Main.line.b0", 0)
				if v, err := b.Value("Main.line"); err != nil || v[32] != 8 || v[16] != 9 {
					t.Errorf("% x, %v", v, err)
				}
				if s, err := d.Symbol(ctx, "Main.line.b0"); err != nil || d.Write(ctx, s.Group, s.Offset, []byte{1}) != nil {
					t.Errorf("%+v, %v", s, err)
				}
				if v, err := b.Value("Main.line"); err != nil || v[32] != 9 {
					t.Errorf("% x, %v", v, err)
				}
				// What has bytes of its own.
				before, _ := b.Value("Main.line")
				set(t, b, "Main.line.common", 5, 5)
				set(t, b, "Main.other", 6, 6)
				set(t, b, "Main.line.p^.speed", 7, 7)
				holds(t, b, "Main.line", before...)
				holds(t, b, "Main.line.p^", 7, 7, 0, 0, 0, 0, 0, 0)

				// The addresses that clients get say the same.
				list, err := d.Symbols(ctx)
				if err != nil {
					t.Fatal(err)
				}
				at := map[string]adscodec.Symbol{}
				for _, v := range list {
					at[strings.ToLower(v.Name)] = v
				}
				base := at["main.line"].Offset
				if a, bit := at["main.line.axes[2].count"], at["main.line.b3"]; len(list) != len(line()) || a.Offset != base+4+8+4 || bit.Group != adscodec.GroupMemoryBit || bit.Offset != 8*(base+32)+3 || bit.Flags&adscodec.SymbolFlagBitValue == 0 {
					t.Errorf("%d symbols, %+v, %+v", len(list), a, bit)
				}
				// More types change nothing about them.
				if err := b.AddTypes(adscodec.DataType{Name: "T_More", Type: "INT", DataType: 2, Size: 2}); err != nil {
					t.Error(err)
				}
			})
		})
	}
}

// TestSharedNotifications subscribes to a structure and to its member, and writes the other.
func TestSharedNotifications(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := empty(t)
		if err := errors.Join(b.AddTypes(sharedTypes()...), b.AddSymbols([]adscodec.Symbol{named("Main.a.count", "DINT", 4), named("Main.a", "ST_Axis", 8)}, true)); err != nil {
			t.Fatal(err)
		}
		d, ctx := dial(t, b), t.Context()
		got := map[string]chan []byte{}
		for name, size := range map[string]int{"Main.a": 8, "Main.a.count": 4} {
			s, err := d.Open(ctx, name)
			if err != nil {
				t.Fatal(err)
			}
			c := make(chan []byte, 10)
			got[name] = c
			if _, err := d.Subscribe(ctx, client.SubscribeRequest{Group: s.Symbol().Group, Offset: s.Symbol().Offset, Length: size}, func(s client.Sample) { c <- s.Data }); err != nil {
				t.Fatal(err)
			}
			<-c // the first value
		}
		for _, write := range []func() error{
			func() error { return client.Write[int32](ctx, d, "Main.a.count", 3) },
			func() error { return b.SetValue("Main.a", []byte{0, 0, 0, 0, 3 + 1, 0, 0, 0}) },
		} {
			if err := write(); err != nil {
				t.Fatal(err)
			}
			w, m := <-got["Main.a"], <-got["Main.a.count"]
			if !bytes.Equal(w[4:], m) || m[0] < 3 {
				t.Errorf("% x and % x", w, m)
			}
		}
	})
}

// TestSharedAccess has members with other rights than their structure.
func TestSharedAccess(t *testing.T) {
	const fixed = adscodec.SymbolFlagReadOnly
	synctest.Test(t, func(t *testing.T) {
		b := empty(t)
		if err := errors.Join(b.AddTypes(sharedTypes()...), b.AddSymbols([]adscodec.Symbol{
			named("W", "ST_Axis", 8), named("W.count", "DINT", 4, fixed),
			named("R", "ST_Axis", 8, fixed), named("R.count", "DINT", 4),
			named("U", "U_Raw", 4, fixed), named("U.low", "INT", 2), named("U.whole", "DINT", 4),
			named("L", "FB_Line", 48, fixed), named("L.b3", "BIT", 1),
			named("After", "INT", 2),
		}, true)); err != nil {
			t.Fatal(err)
		}
		d := dial(t, b)
		at := map[string]adscodec.Symbol{}
		list, err := d.Symbols(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range list {
			at[v.Name] = v
		}
		for _, c := range []struct {
			name         string
			offset, size uint32
			ok           bool
		}{
			{"W", 0, 2, true}, {"W", 0, 4, true}, {"W", 0, 8, false}, {"W", 4, 4, false}, {"W", 7, 1, false}, {"W.count", 0, 4, false},
			{"R", 0, 2, false}, {"R", 0, 8, false}, {"R", 4, 4, true}, {"R.count", 0, 4, true}, {"R", 3, 5, false},
			{"U", 0, 4, true}, {"U.low", 0, 2, true}, {"U.whole", 0, 4, true},
			{"L", 32, 1, false}, {"L.b3", 0, 1, true}, {"After", 0, 2, true},
			{"U", 0, 5, false}, // and the first byte of the next one, which is read-only
		} {
			s := at[c.name]
			err := d.Write(t.Context(), s.Group, s.Offset+c.offset, make([]byte, c.size))
			if c.ok && err != nil || !c.ok && !errors.Is(err, adscodec.CodeInvalidAccess) {
				t.Errorf("%s+%d, %d bytes: %v", c.name, c.offset, c.size, err)
			}
		}
	})
}

// TestSharedContradictions has lists that cannot be true. Nothing of them is added.
func TestSharedContradictions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := empty(t)
		if err := errors.Join(b.AddTypes(sharedTypes()...),
			b.AddSymbol(server.Symbol{Name: "Early.count", Type: "DINT"}), b.AddSymbol(server.Symbol{Name: "Early2.common", Type: "INT"}),
			b.HandleSymbol("Given.speed", "INT", func(context.Context, server.Request) ([]byte, error) { return []byte{1, 0}, nil }, nil)); err != nil {
			t.Fatal(err)
		}
		axis, long := named("M", "ST_Axis", 8), strings.Repeat("a.", 2048)+"b"
		for _, c := range []struct {
			want string
			list []adscodec.Symbol
		}{
			{"no such part", []adscodec.Symbol{axis, named("M.nothing", "INT", 2)}},
			{"no such part", []adscodec.Symbol{axis, named("M.speed.x", "INT", 2)}},
			{"no such part", []adscodec.Symbol{axis, named("M[1]", "INT", 2)}},
			{"no such part", []adscodec.Symbol{named("M", "ARRAY [1..3] OF ST_Axis", 24), named("M[4]", "ST_Axis", 8)}},
			{"no such part", []adscodec.Symbol{named("M", "FB_Line", 48), named("M.hollow", "ST_Hollow", 1)}},
			{"INT with 2", []adscodec.Symbol{axis, named("M.speed", "DINT", 4)}},
			{"INT with 2", []adscodec.Symbol{axis, named("M.speed", "UINT", 2)}},
			{"not described", []adscodec.Symbol{named("M", "FB_Unknown", 8), named("M.x", "INT", 2)}},
			{"not described", []adscodec.Symbol{named("M", "FB_Line", 48), named("M.wide", "BIT", 1)}},
			{"exists with bytes of its own", []adscodec.Symbol{named("Early", "ST_Axis", 8)}},
			{"exists with bytes of its own", []adscodec.Symbol{named("Given", "ST_Axis", 8)}},
			{"exists", []adscodec.Symbol{axis, named("m", "INT", 2)}},
		} {
			reversed := slices.Clone(c.list)
			slices.Reverse(reversed)
			for _, list := range [][]adscodec.Symbol{c.list, reversed} {
				if err := b.AddSymbols(list, true); !errors.Is(err, server.ErrSymbol) || !strings.Contains(err.Error(), c.want) {
					t.Errorf("%+v: %v, want %s", list, err, c.want)
				}
				if _, err := b.Value("M"); err == nil {
					t.Fatalf("%s: M was added", c.want)
				}
			}
		}
		// A static member is another variable, and a very long name is no part of anything.
		if err := b.AddSymbols([]adscodec.Symbol{named("Early2", "FB_Line", 48), named("a", "INT", 2), named(long, "INT", 2)}, true); err != nil {
			t.Error(err)
		}
	})
}

// TestSharedAliases goes to what a pointer refers to by an alias of its type.
func TestSharedAliases(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := empty(t)
		if err := errors.Join(b.AddTypes(append(sharedTypes(),
			adscodec.DataType{Name: "P_Axis", Type: "REFERENCE TO ST_Axis", DataType: whole, Size: 8},
			adscodec.DataType{Name: "I_Axis", DataType: whole, Size: 8, Flags: 1 << 10})...),
			b.AddSymbols([]adscodec.Symbol{named("r", "P_Axis", 8), named("r.speed", "INT", 2), named("i", "I_Axis", 8), named("i.speed", "INT", 2)}, true)); err != nil {
			t.Fatal(err)
		}
		// Behind a pointer can be more elements than its type says.
		if err := errors.Join(b.AddTypes(adscodec.DataType{Name: "ARRAY [1..1] OF INT", Type: "INT", DataType: 2, Size: 2, Dimensions: []adscodec.Dimension{{Lower: 1, Length: 1}}}),
			b.AddSymbols([]adscodec.Symbol{named("p^", "ARRAY [1..1] OF INT", 2), named("p^[1]", "INT", 2), named("p^[2]", "INT", 2)}, true)); err != nil {
			t.Fatal(err)
		}
		set(t, b, "p^[1]", 1, 1)
		set(t, b, "p^[2]", 2, 2)
		holds(t, b, "p^", 1, 1)
		set(t, b, "r.speed", 1, 1)
		set(t, b, "i.speed", 1, 1)
		holds(t, b, "r", 0, 0, 0, 0, 0, 0, 0, 0)
		holds(t, b, "i", 0, 0, 0, 0, 0, 0, 0, 0)
	})
}

// TestSharedInFile has the sensors of a real project: their raw value is a symbol of its own.
func TestSharedInFile(t *testing.T) {
	text, err := os.ReadFile(filepath.Join("..", "tmc", "testdata", "plc-design-patterns_strategy.tmc"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := tmc.Parse(text, tmc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		b := empty(t)
		sized := slices.DeleteFunc(f.Modules[0].Symbols, func(v adscodec.Symbol) bool { return v.Size == 0 })
		if err := errors.Join(b.AddTypes(f.Types...), b.AddSymbols(sized, true)); err != nil {
			t.Fatal(err)
		}
		d := dial(t, b)
		for i, name := range []string{"MAIN.fbSensor1", "MAIN.fbSensor2"} {
			if err := client.Write(t.Context(), d, name+".rawValue", float32(i)+1.5); err != nil {
				t.Fatal(err)
			}
			v, err := b.Value(name)
			if raw, _ := b.Value(name + ".rawValue"); err != nil || !bytes.Equal(v[16:20], raw) || raw[3] == 0 {
				t.Errorf("% x, % x, %v", v, raw, err)
			}
		}
	})
}
