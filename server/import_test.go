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
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
	"github.com/otfabric/go-ads/tmc"
)

// empty serves a device without symbols until the test ends.
func empty(t *testing.T) *bench {
	t.Helper()
	b := &bench{ln: pipe.Listen("192.0.2.10:48898")}
	var err error
	if b.Server, err = server.New(plc, server.WithRoute(clientID, clientIP)); err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- b.Serve(b.ln) }()
	t.Cleanup(func() { _ = b.Close(); <-served })
	return b
}

// TestSymbolsOfFile makes a device from the .tmc file of each project, and compares what a
// client finds with the file.
func TestSymbolsOfFile(t *testing.T) {
	files, err := filepath.Glob("../tmc/testdata/*.tmc")
	if err != nil || len(files) != 3 {
		t.Fatal(files, err)
	}
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := tmc.Parse(b, tmc.Options{})
		if err != nil {
			t.Fatal(err)
		}
		synctest.Test(t, func(t *testing.T) {
			b := empty(t)
			if err := b.AddTypes(f.Types...); err != nil {
				t.Fatal(name, err)
			}
			want := f.Modules[0].Symbols
			hollow := func(v adscodec.Symbol) bool { return v.Size == 0 }
			if i := slices.IndexFunc(want, hollow); i >= 0 { // a variable of a structure without members
				if err := b.AddSymbols(want, true); !errors.Is(err, server.ErrSymbol) || !strings.Contains(err.Error(), want[i].Name) {
					t.Error(name, err)
				}
				want = slices.DeleteFunc(want, hollow)
			}
			if err := b.AddSymbols(want, true); err != nil {
				t.Fatal(name, err)
			}
			d := dial(t, b)
			got, err := d.Symbols(t.Context())
			if err != nil {
				t.Fatal(name, err)
			}
			at := map[string]adscodec.Symbol{}
			for _, v := range got {
				at[v.Name] = v
			}
			if len(want) == 0 {
				t.Error(name, "has no symbols")
			}
			for _, v := range want {
				g, ok := at[v.Name]
				if !ok || g.Type != v.Type || g.Comment != v.Comment || g.Size != v.Size || g.Flags&adscodec.SymbolFlagReadOnly != 0 {
					t.Errorf("%s: %+v, want %+v", name, g, v)
				}
			}
		})
	}
}

// TestSymbolsOfDevice makes a device from the symbol table of another one.
func TestSymbolsOfDevice(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		if err := b.AddSymbol(server.Symbol{Name: "Main.kept", Type: "DINT", Persistent: true, Writable: true}); err != nil {
			t.Fatal(err)
		}
		if err := b.AddSymbol(server.Symbol{Name: "Main.fixed", Type: "INT", Data: []byte{1, 2}}); err != nil {
			t.Fatal(err)
		}
		list, err := dial(t, b).Symbols(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		twin := empty(t)
		if err := twin.AddSymbols(nil, true); err != nil {
			t.Error(err)
		}
		if err := twin.AddSymbols(list, true); err != nil {
			t.Fatal(err)
		}
		if v, err := twin.Value("main.FIXED"); err != nil || !bytes.Equal(v, []byte{0, 0}) {
			t.Errorf("% x, %v", v, err)
		}
		// The types of a symbol can still come when it is persistent.
		if err := twin.AddTypes(adscodec.DataType{Name: "T_New", Type: "INT", Size: 2, DataType: 2}); err != nil {
			t.Error(err)
		}
		again, err := dial(t, twin).Symbols(t.Context())
		if err != nil || len(again) != len(list) {
			t.Fatal(len(again), err)
		}
		for i, v := range again {
			w := list[i]
			if v.Name != w.Name || v.Flags != w.Flags {
				t.Errorf("%+v, want %+v", v, w)
			}
		}
	})
}

// TestSymbolsAllOrNone has a symbol in the middle that cannot be added.
func TestSymbolsAllOrNone(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		d := dial(t, b)
		before, err := d.Symbols(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		version, err := d.Read(t.Context(), adscodec.GroupSymbolVersion, 0, 1)
		if err != nil {
			t.Fatal(err)
		}
		list := []adscodec.Symbol{{Name: "Main.one", Type: "DINT"}, {Name: "Main.two", Type: "ST_Unknown"}}
		if err := b.AddSymbols(list, true); !errors.Is(err, server.ErrSymbol) || !strings.Contains(err.Error(), "Main.two") {
			t.Error(err)
		}
		if _, err := b.Value("Main.one"); !errors.Is(err, server.ErrSymbol) {
			t.Error(err)
		}
		if v, err := d.Read(t.Context(), adscodec.GroupSymbolVersion, 0, 1); err != nil || !bytes.Equal(v, version) {
			t.Errorf("version %d, was %d, %v", v, version, err)
		}
		if err := b.AddSymbols(list[:1], false); err != nil {
			t.Fatal(err)
		}
		after, err := d.Symbols(t.Context())
		if err != nil || len(after) != len(before)+1 || after[len(before)].Name != "Main.one" || after[len(before)].Flags&adscodec.SymbolFlagReadOnly == 0 {
			t.Errorf("%+v, %v", after[len(before):], err)
		}
	})
}

func TestPublish(t *testing.T) {
	const group, offset = 0x8001, 4
	run(t, nil, func(t *testing.T, b *bench) {
		d := dial(t, b)
		request := client.SubscribeRequest{Group: group, Offset: offset, Length: 2}
		got := make(chan []byte, 10)
		keep := func(s client.Sample) { got <- s.Data }
		_, err := d.Subscribe(t.Context(), request, keep)
		code(t, "nothing published", err, adscodec.CodeInvalidIndexGroup)
		data := []byte{1, 2, 3}
		if err := b.Publish(group, offset, data); err != nil {
			t.Fatal(err)
		}
		data[0] = 9 // the server has a copy
		if _, err := d.Subscribe(t.Context(), request, keep); err != nil {
			t.Fatal(err)
		}
		if v := <-got; !bytes.Equal(v, []byte{1, 2}) {
			t.Errorf("% x", v)
		}
		if err := b.Publish(group, offset, []byte{5, 6, 7}); err != nil {
			t.Fatal(err)
		}
		if v := <-got; !bytes.Equal(v, []byte{5, 6}) {
			t.Errorf("% x", v)
		}
		for want, r := range map[adscodec.ReturnCode]client.SubscribeRequest{
			adscodec.CodeInvalidSize:           {Group: group, Offset: offset, Length: 4},
			adscodec.CodeInvalidIndexGroup:     {Group: group, Offset: offset + 1, Length: 1},
			adscodec.CodeTransModeNotSupported: {Group: group, Offset: offset, Length: 1, Mode: adscodec.TransOnChangeInContext},
		} {
			_, err := d.Subscribe(t.Context(), r, keep)
			code(t, "refused", err, want)
		}
		// The reads of the address are those of its handler.
		_, err = d.Read(t.Context(), group, offset, 2)
		code(t, "no handler", err, adscodec.CodeInvalidIndexGroup)
		if err := b.HandleRead(group, func(context.Context, server.Request) ([]byte, error) { return []byte{5, 6}, nil }); err != nil {
			t.Fatal(err)
		}
		if v, err := d.Read(t.Context(), group, offset, 2); err != nil || !bytes.Equal(v, []byte{5, 6}) {
			t.Errorf("% x, %v", v, err)
		}
	})
}

func TestPublishRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := server.New(plc)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		if err := s.Publish(1, 1, []byte{1}); err != nil {
			t.Fatal(err)
		}
		for want, err := range map[string]error{
			"size 0":                s.Publish(1, 1, nil),
			"size 2, was 1":         s.Publish(1, 1, []byte{1, 2}),
			"size 268435456":        s.Publish(1, 1, make([]byte, 1<<28)),
			"belongs to the server": s.Publish(adscodec.GroupSymbolVersion, 0, []byte{1}),
		} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%v, want %s", err, want)
			}
		}
		for i := range uint32(1<<16 - 1) {
			if err := s.Publish(2, i, []byte{1}); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Publish(3, 0, []byte{1}); err == nil || !strings.Contains(err.Error(), "too many") {
			t.Error(err)
		}
		if err := s.Publish(2, 0, []byte{2}); err != nil {
			t.Error(err)
		}
	})
}
