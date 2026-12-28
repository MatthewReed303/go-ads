// SPDX-License-Identifier: MIT

package server_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

func pointers(t *testing.T, s *bench) {
	t.Helper()
	ref := func(name, typ string, at uint32) adscodec.DataType {
		return adscodec.DataType{Name: name, Type: typ, DataType: 65, Offset: at, Size: 8}
	}
	err := errors.Join(
		s.AddTypes(
			adscodec.DataType{Name: "ST_Axis", DataType: 65, Size: 4, Members: []adscodec.DataType{
				{Name: "speed", Type: "INT", DataType: 2, Size: 2}, {Name: "count", Type: "INT", DataType: 2, Offset: 2, Size: 2}}},
			adscodec.DataType{Name: "ST_Links", DataType: 65, Size: 24, Members: []adscodec.DataType{
				ref("p", "POINTER TO ST_Axis", 0), ref("r", "REFERENCE TO ST_Axis", 8), ref("any", "PVOID", 16)}},
			adscodec.DataType{Name: "POINTER TO ST_Axis", DataType: 65, Size: 8, Flags: 1 << 23},
			adscodec.DataType{Name: "P_Axis", Type: "POINTER TO ST_Axis", DataType: 65, Size: 8},
			adscodec.DataType{Name: "BIT8", DataType: 65, Size: 1, Members: []adscodec.DataType{{Name: "b", Type: "BIT", DataType: 33, Size: 1, Offset: 3, Flags: adscodec.TypeFlagBitValues}}},
		),
	)
	for _, x := range []server.Symbol{
		{Name: "Main.axis", Type: "ST_Axis", Writable: true, Data: []byte{5, 0, 6, 0}},
		{Name: "Main.fixed", Type: "ST_Axis", Data: []byte{7, 0, 8, 0}},
		{Name: "Main.links", Type: "ST_Links", Writable: true},
		{Name: "Main.p", Type: "P_Axis"},
		{Name: "p", Type: "POINTER TO INT", Size: 4},
		{Name: "Main.pp", Type: "POINTER TO POINTER TO ST_Axis", Size: 8},
		{Name: "Main.r", Type: "REFERENCE TO ST_Axis", Size: 8},
		{Name: "Main.unknown", Type: "POINTER TO ST_None", Size: 8},
		{Name: "Main.bits", Type: "BIT8"},
		{Name: "Main.last", Type: "INT"},
	} {
		err = errors.Join(err, s.AddSymbol(x))
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestSetPointer(t *testing.T) { run(t, nil, testSetPointer) }

func testSetPointer(t *testing.T, s *bench) {
	pointers(t, s)
	ctx, d := t.Context(), dial(t, s)
	axis := map[string]any{"speed": int64(5), "count": int64(6)}
	read := func(name string, want any) {
		t.Helper()
		if got, err := client.Read[any](ctx, d, name); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, %v; want %v", name, got, err, want)
		}
	}
	missing := func(name string) {
		t.Helper()
		if got, err := client.Read[any](ctx, d, name); !errors.Is(err, adscodec.CodeSymbolNotFound) {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
	missing("Main.p^") // no pointer is followed yet
	for name, target := range map[string]string{
		"Main.links.p": "Main.axis", "Main.links.r": "Main.fixed", "Main.p": "main.AXIS", "p": "Main.axis.count",
		"Main.pp": "Main.links.p", "Main.r": "Main.axis",
	} {
		if err := s.SetPointer(name, target); err != nil {
			t.Fatal(name, err)
		}
	}
	for _, name := range []string{"Main.links.p^", "Main.p^", "Main.pp^^", "Main.r"} {
		read(name, axis)
	}
	read("Main.links.p^.speed", int64(5))
	read("Main.links.r", map[string]any{"speed": int64(7), "count": int64(8)})
	read("Main.links.r.count", int64(8))
	read("p^", int64(6))

	// The name says what the target is, as the tests of ads-client expect of a PLC.
	sym, err := d.Symbol(ctx, "Main.r")
	target, err2 := d.Symbol(ctx, "Main.axis")
	if err != nil || err2 != nil || sym.Type != "ST_Axis" || sym.Size != 4 || sym.Offset != target.Offset || sym.Name != "Main.r" || sym.Flags&adscodec.SymbolFlagReadOnly != 0 {
		t.Errorf("%+v, %v, %v", sym, err, err2)
	}
	if sym, err = d.Symbol(ctx, "Main.links.r"); err != nil || sym.Flags&adscodec.SymbolFlagReadOnly == 0 {
		t.Errorf("a target that is read-only: %+v, %v", sym, err)
	}

	// The target says what a client may write, and not the pointer.
	if err := client.Write[any](ctx, d, "Main.p^.speed", 50); err != nil {
		t.Error(err)
	}
	read("Main.axis.speed", int64(50))
	if err := client.Write[any](ctx, d, "Main.links.r.speed", 1); !errors.Is(err, adscodec.CodeInvalidAccess) {
		t.Errorf("a read-only target: %v", err)
	}

	// A handle stays with its target, and the name does not.
	v, err := client.Open[any](ctx, d, "Main.p^")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetPointer("Main.p", "Main.fixed"); err != nil {
		t.Fatal(err)
	}
	if got, err := v.Read(ctx); err != nil || got.(map[string]any)["speed"] != int64(50) {
		t.Errorf("%v, %v", got, err)
	}
	read("Main.p^.speed", int64(7))

	// A client that may write the pointer moves it.
	fixed, err := client.Read[any](ctx, d, "Main.p")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.WritePointer(ctx, d, "Main.links.p", fixed.(uint64)); err != nil {
		t.Fatal(err)
	}
	read("Main.links.p^.speed", int64(7))

	// To nothing, and to what is no symbol.
	if err := errors.Join(s.SetPointer("Main.p", ""), s.SetPointer("Main.r", "")); err != nil {
		t.Fatal(err)
	}
	missing("Main.p^")
	missing("Main.p^.speed")
	missing("Main.r.speed")
	if sym, err := d.Symbol(ctx, "Main.r"); err != nil || sym.Size != 8 {
		t.Errorf("a reference to nothing is its bytes: %+v, %v", sym, err)
	}
	last, err := d.Symbol(ctx, "Main.last")
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range []uint64{1, 0xFFFF, 0x10000 + uint64(last.Offset), 0x10000 + uint64(last.Offset) + 2, 1 << 40, 1<<64 - 1} {
		if err := client.WritePointer(ctx, d, "Main.links.p", address); err != nil {
			t.Fatal(err)
		}
		missing("Main.links.p^") // 4 bytes, and the last symbol has 2
	}
	for _, name := range []string{"Main.links.any^", "Main.r^", "Main.axis^", "Main.p^^", "Main.links.p^[1]", "^", "Main.none^", "Main.links.r[", "Main.unknown^",
		"Main.p" + strings.Repeat("^", 5000)} {
		if _, err := s.Value(name); !errors.Is(err, server.ErrSymbol) {
			t.Errorf("%.40s: %v", name, err)
		}
	}
}

func TestSetPointerRefused(t *testing.T) { run(t, nil, testSetPointerRefused) }

func testSetPointerRefused(t *testing.T, s *bench) {
	pointers(t, s)
	for _, c := range []struct{ name, target, want string }{
		{"Main.none", "Main.axis", "not found"},
		{"Main.axis", "Main.fixed", "ST_Axis is no pointer"},
		{"Main.links.any", "Main.axis", "PVOID is no pointer"},
		{"Main.unknown", "Main.axis", "known size"},
		{"Main.p", "Main.none", "the target \"Main.none\": not found"},
		{"Main.p", "Main.bits.b", "has no address"},
		{"Main.p", "Main.last", "2 bytes, and ST_Axis has 4"},
	} {
		if err := s.SetPointer(c.name, c.target); !errors.Is(err, server.ErrSymbol) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s to %s: %v, want %q", c.name, c.target, err, c.want)
		}
	}
	if b, err := s.Value("Main.p"); err != nil || !reflect.DeepEqual(b, make([]byte, 8)) {
		t.Errorf("% x, %v", b, err)
	}
}
