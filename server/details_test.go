// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// A route that the other side cannot use keeps its flag from the client to the table of the
// device and back, next to one without it.
func TestUnidirectionalRoute(t *testing.T) {
	system(t, []uint16{10000}, func(t *testing.T, on map[uint16]*server.Server, c *client.Client, _ *routed) {
		ctx, d := t.Context(), at(c, 10000)
		var table []adscodec.RouteEntry
		works(t, "serve", on[10000].ServeRoutes(server.RouteService{
			List: func(context.Context) ([]adscodec.RouteEntry, error) { return table, nil },
			Add:  func(_ context.Context, r adscodec.RouteEntry) error { table = append(table, r); return nil },
		}))
		oneWay := adscodec.RouteEntry{Name: "one way", NetID: clientID, Address: "192.0.2.20", Transport: 1, Flags: adscodec.RouteFlagUnidirectional | adscodec.RouteFlagTemporary, Timeout: 5}
		both := adscodec.RouteEntry{Name: "both ways", NetID: ams.NetID{192, 0, 2, 30, 1, 1}, Address: "192.0.2.30", Transport: 1}
		works(t, "add", d.AddRoute(ctx, oneWay))
		works(t, "add", d.AddRoute(ctx, both))
		if len(table) != 2 || table[0] != oneWay || table[0].Flags&adscodec.RouteFlagUnidirectional == 0 || table[1].Flags != 0 {
			t.Errorf("the device got %+v", table)
		}
		got, err := d.Routes(ctx)
		gives(t, "the routes", got, err, []adscodec.RouteEntry{oneWay, both})
		if len(got) == 2 {
			gives(t, "the names of the flags", got[0].Flags.Names(), nil, []string{"temporary", "unidirectional"})
		}
	})
}

// The type behind a pointer or a reference, and the other flags of a type: a client that
// reads the type table gets what the device was given.
func TestTypeTargets(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		axis := adscodec.GUID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
		types := []adscodec.DataType{
			{Name: "ST_Axis", DataType: 65, Size: 2, GUID: axis, Flags: adscodec.TypeFlagDataType | adscodec.TypeFlagGUID, Members: []adscodec.DataType{{Name: "speed", Type: "INT", DataType: 2, Size: 2, Flags: adscodec.TypeFlagDataItem}}},
			{Name: "POINTER TO ST_Axis", DataType: 65, Size: 8, Flags: adscodec.TypeFlagDataType | adscodec.TypeFlagTargets | adscodec.TypeFlagExtended | 1<<23, ExtendedFlags: 5, Targets: []adscodec.GUID{axis}},
			{Name: "REFERENCE TO ST_Axis", DataType: 65, Size: 8, Flags: adscodec.TypeFlagDataType | adscodec.TypeFlagTargets | 1<<23, Targets: []adscodec.GUID{axis, {}}},
		}
		if err := errors.Join(b.AddTypes(types...), b.AddSymbol(server.Symbol{Name: "Main.p", Type: "POINTER TO ST_Axis"})); err != nil {
			t.Fatal(err)
		}
		d := dial(t, b)
		table, err := d.Types(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range types {
			got, ok := table.Lookup(want.Name)
			if !ok || !reflect.DeepEqual(got.Targets, want.Targets) || got.ExtendedFlags != want.ExtendedFlags || got.GUID != want.GUID || got.Flags&(adscodec.TypeFlagTargets|adscodec.TypeFlagExtended) != want.Flags&(adscodec.TypeFlagTargets|adscodec.TypeFlagExtended) {
				t.Errorf("%s: %+v, %t", want.Name, got, ok)
			}
		}
		// The address is read, and never written.
		if v, err := client.Open[uint64](t.Context(), d, "Main.p"); err != nil || !errors.Is(v.Writable(), adscodec.ErrUnsupportedType) {
			t.Errorf("a pointer that can be written: %v", err)
		}
	})
}

// The commands of the process image are index groups that the application answers: the
// requests of a client reach its handlers with their bytes, and without a handler the device
// has no such group.
func TestImageCommands(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		ctx, d := t.Context(), dial(t, b)
		groups := []uint32{adscodec.GroupInputClear, adscodec.GroupOutputClear, adscodec.GroupImageExchange, adscodec.GroupImageWatchdog}
		for _, g := range groups {
			code(t, "no handler", d.Write(ctx, g, 0, []byte{1}), adscodec.CodeInvalidIndexGroup)
		}
		inputs, outputs := []byte{1, 2, 3, 4}, []byte{5, 6, 7, 8}
		var watchdog []byte
		clear := func(image []byte) server.Handler {
			return func(_ context.Context, r server.Request) ([]byte, error) {
				if int(r.Offset)+len(r.Data) > len(image) || len(r.Data) == 0 {
					return nil, adscodec.CodeInvalidIndexOffset
				}
				clear(image[r.Offset:][:len(r.Data)])
				return nil, nil
			}
		}
		err := errors.Join(
			b.HandleChange(adscodec.GroupInputClear, clear(inputs)), b.HandleChange(adscodec.GroupOutputClear, clear(outputs)),
			b.HandleChange(adscodec.GroupImageExchange, func(_ context.Context, r server.Request) ([]byte, error) {
				if r.Command != adscodec.CmdReadWrite || len(r.Data) != len(outputs) || r.ReadLength != len(inputs) {
					return nil, adscodec.CodeInvalidSize
				}
				copy(outputs, r.Data)
				return inputs, nil
			}),
			b.HandleChange(adscodec.GroupImageWatchdog, func(_ context.Context, r server.Request) ([]byte, error) {
				watchdog = r.Data
				return nil, nil
			}))
		if err != nil {
			t.Fatal(err)
		}
		works(t, "clear two inputs", d.Write(ctx, adscodec.GroupInputClear, 1, []byte{0, 0}))
		gives(t, "the inputs", inputs, nil, []byte{1, 0, 0, 4})
		code(t, "behind the image", d.Write(ctx, adscodec.GroupOutputClear, 3, []byte{0, 0}), adscodec.CodeInvalidIndexOffset)
		gives(t, "the outputs", outputs, nil, []byte{5, 6, 7, 8})
		got, err := d.ReadWrite(ctx, adscodec.GroupImageExchange, 0, 4, []byte{9, 9, 9, 9})
		gives(t, "the exchange", got, err, []byte{1, 0, 0, 4})
		gives(t, "the outputs", outputs, nil, []byte{9, 9, 9, 9})
		code(t, "an exchange without outputs", d.Write(ctx, adscodec.GroupImageExchange, 0, []byte{1}), adscodec.CodeInvalidSize)
		works(t, "the watchdog", d.Write(ctx, adscodec.GroupImageWatchdog, 0, []byte{0xE8, 3, 0, 0}))
		gives(t, "the watchdog", watchdog, nil, []byte{0xE8, 3, 0, 0})
		_, err = d.Read(ctx, adscodec.GroupInputClear, 0, 1)
		if err == nil {
			t.Error("a command that can be read")
		}
		gives(t, "the outputs at the end", outputs, nil, []byte{9, 9, 9, 9})
	})
}
