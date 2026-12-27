// SPDX-License-Identifier: MIT

package client

import (
	"encoding/binary"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
)

var (
	noSuchService = []byte{1, 7, 0, 0} // CodeServiceNotSupported
	noSuchSymbol  = []byte{0x10, 7, 0, 0}
)

// The symbols of a TwinCAT 2.11, read from a device without 0xF00F.
func TestRecordedSymbolsOfOlderDevice(t *testing.T) {
	table, err := os.ReadFile("../adscodec/testdata/types/plc4x_twincat-2.11.2623_symbol-upload.bin")
	if err != nil {
		t.Fatal(err)
	}
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		size := binary.LittleEndian.AppendUint32([]byte{26, 0, 0, 0}, uint32(len(table)))
		d.answers(t, noSuchService, counted(size...), counted(table...))
		got, err := c.Device(plcAddr).Symbols(t.Context())
		if err != nil || len(got) != 26 {
			t.Fatalf("%d symbols, %v", len(got), err)
		}
		if s := got[25]; s.Name != "MAIN.TN_SAYAC" || s.Type != "TON" || s.Offset != 0 {
			t.Errorf("%+v", s)
		}
	})
}

// Devices that have only the services of the first TwinCAT 2.
func TestOlderSymbols(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		dev, ctx := c.Device(plcAddr), t.Context()
		entry := adscodec.Symbol{Name: ".x", Type: "INT16", Group: 0x4020, Offset: 6, Size: 2, DataType: 2}
		table, err := entry.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		short := adscodec.UploadInfo{Symbols: 1, SymbolBytes: uint32(len(table))}.Append(nil)[:8]
		for name, code := range map[string][]byte{"no service": noSuchService, "no group": refusal} {
			d.answers(t, code, counted(short...), counted(table...))
			if got, err := dev.Symbols(ctx); err != nil || !reflect.DeepEqual(got, []adscodec.Symbol{entry}) {
				t.Errorf("%s: %+v, %v", name, got, err)
			}
			d.answers(t, code, counted(0x20, 0x40, 0, 0, 6, 0, 0, 0, 2, 0, 0, 0))
			if got, err := dev.Symbol(ctx, "Main.x"); err != nil || !reflect.DeepEqual(got, adscodec.Symbol{Name: "Main.x", Group: 0x4020, Offset: 6, Size: 2}) {
				t.Errorf("%s: %+v, %v", name, got, err)
			}
		}
		// The type table needs the numbers that such a device does not give.
		d.answers(t, noSuchService)
		if _, err := dev.typeTable(ctx); !errors.Is(err, adscodec.CodeServiceNotSupported) {
			t.Error(err)
		}
		for _, c := range []struct {
			name           string
			first, second  []byte
			symbols, place error
		}{
			{"neither", noSuchService, refusal, adscodec.CodeServiceNotSupported, adscodec.CodeServiceNotSupported},
			{"unknown", noSuchService, noSuchSymbol, adscodec.CodeServiceNotSupported, adscodec.CodeSymbolNotFound},
			{"nonsense", noSuchService, counted(1, 2, 3), ErrInvalidAnswer, ErrInvalidAnswer},
			{"no answer", noSuchService, nil, ErrTimeout, ErrTimeout},
		} {
			d.answers(t, c.first, c.second)
			if got, err := dev.Symbols(ctx); got != nil || !errors.Is(err, c.symbols) {
				t.Errorf("%s: %v, %v", c.name, got, err)
			}
			d.answers(t, c.first, c.second)
			if got, err := dev.Symbol(ctx, "Main.x"); got.Name != "" || !errors.Is(err, c.place) {
				t.Errorf("%s: %+v, %v", c.name, got, err)
			}
		}
		// An unknown name is an answer: nothing else is asked for.
		commands := d.answers(t, noSuchSymbol)
		_, err = dev.Symbol(ctx, "Main.x")
		want(t, err, adscodec.CodeSymbolNotFound)
		if len(commands()) != 1 {
			t.Error(commands())
		}
	})
}

// Every way to open a symbol works on a device that tells only its place, and none gives
// its bytes a type.
func TestOpenOlderSymbols(t *testing.T) {
	place := counted(0x20, 0x40, 0, 0, 6, 0, 0, 0, 2, 0, 0, 0)
	wants := adscodec.Symbol{Name: "Main.x", Group: 0x4020, Offset: 6, Size: 2}
	table, err := adscodec.NewTypes(nil, adscodec.TypeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	run(t, single(9), func(t *testing.T, c *Client, d *device) {
		dev, ctx := c.Device(plcAddr), t.Context()
		for name, code := range map[string][]byte{"no service": noSuchService, "no group": refusal} {
			d.answers(t, counted(1, 0, 0, 0), code, place)
			one, err := dev.Open(ctx, "Main.x")
			if err != nil || !reflect.DeepEqual(one.Symbol(), wants) {
				t.Fatalf("%s: %+v, %v", name, one, err)
			}
			d.answers(t, counted(2, 0, 0, 0), counted(3, 0, 0, 0), code, code, place, noSuchSymbol, ok())
			got, err := dev.SumOpen(ctx, []string{"Main.x", "Main.y"})
			if err != nil || got[0].Err != nil || !reflect.DeepEqual(got[0].Handle.Symbol(), wants) || !errors.Is(got[1].Err, adscodec.CodeSymbolNotFound) {
				t.Fatalf("%s: %+v, %v", name, got, err)
			}
			d.answers(t, counted(5, 6))
			if b, err := got[0].Handle.Read(ctx); err != nil || !reflect.DeepEqual(b, []byte{5, 6}) {
				t.Errorf("%s: %x, %v", name, b, err)
			}
			d.answers(t, ok(), ok())
			if _, err := dev.SumClose(ctx, []*Handle{one, got[0].Handle}); err != nil {
				t.Error(err)
			}
		}
		// A device with neither, and answers that make no sense or do not come.
		for name, c := range map[string]struct {
			second []byte
			all    bool
			want   error
		}{"neither": {refusal, false, adscodec.CodeServiceNotSupported}, "nonsense": {counted(1, 2, 3), false, ErrInvalidAnswer}, "no answer": {nil, true, ErrTimeout}} {
			d.answers(t, counted(1, 0, 0, 0), noSuchService, c.second, ok())
			got, err := dev.SumOpen(ctx, []string{"Main.x"})
			if !c.all && err == nil {
				err = got[0].Err
			}
			if (got == nil) != c.all || !errors.Is(err, c.want) || errors.Is(err, ErrNoHandle) {
				t.Errorf("%s: %+v, %v", name, got, err)
			}
		}
		// Values need the type.
		types := &Types{d: *dev, table: table}
		d.answers(t, counted(1, 0, 0, 0), noSuchService, place, ok())
		_, err := dev.bind(ctx, types, "Main.x")
		want(t, err, adscodec.ErrUnsupportedType)
		d.answers(t, counted(1, 0, 0, 0), noSuchService, place, ok())
		var many error
		if _, err := dev.bindMany(ctx, types, []string{"Main.x"}, func(_ int, err error) { many = err }); err != nil {
			t.Error(err)
		}
		want(t, many, adscodec.ErrUnsupportedType)
		if n := c.Stats().Handles; n != 0 {
			t.Error(n, "handles")
		}
	})
	// With sum commands, but without the entries.
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		done := d.play(
			step{adscodec.GroupSumReadWrite, gets(adscodec.GroupHandleByName, 4, "Main.x"), both(sumItem(0, number(1)))},
			step{adscodec.GroupSumReadWrite, gets(adscodec.GroupInfoByNameEx, maxSymbolEntry, "Main.x"), both(sumItem(adscodec.CodeServiceNotSupported, nil))},
			step{adscodec.GroupSumReadWrite, gets(adscodec.GroupInfoByName, symbolPlace, "Main.x"), both(sumItem(0, place[8:]))})
		got, err := c.Device(plcAddr).SumOpen(t.Context(), []string{"Main.x"})
		<-done
		if err != nil || got[0].Err != nil || !reflect.DeepEqual(got[0].Handle.Symbol(), wants) {
			t.Errorf("%+v, %v", got, err)
		}
	})
}

// Only the structure says that its member is an address. A device that tells no more than
// where the structure is has not said that the member is none, so nothing is written.
func TestPlaceDeclaresNothing(t *testing.T) {
	table, err := adscodec.NewTypes([]adscodec.DataType{{Name: "ST", DataType: 65, Size: 4, Members: []adscodec.DataType{
		{Name: "p", Type: "UDINT", DataType: 19, Size: 4, Flags: 1 << 2}}}}, adscodec.TypeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	entry, err := adscodec.Symbol{Name: "Main.s.p", Type: "UDINT", Group: 0x4020, Offset: 6, Size: 4, DataType: 19}.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	place := counted(0x20, 0x40, 0, 0, 6, 0, 0, 0, 4, 0, 0, 0)
	run(t, single(9), func(t *testing.T, c *Client, d *device) {
		dev, ctx := c.Device(plcAddr), t.Context()
		types := &Types{d: *dev, table: table}
		d.answers(t, counted(1, 0, 0, 0), counted(entry...), noSuchService, place, ok())
		_, err := dev.bind(ctx, types, "Main.s.p")
		want(t, err, adscodec.ErrUnsupportedType)
		d.answers(t, counted(1, 0, 0, 0), counted(entry...), noSuchService, place, ok())
		var many error
		if _, err := dev.bindMany(ctx, types, []string{"Main.s.p"}, func(_ int, err error) { many = err }); err != nil {
			t.Error(err)
		}
		want(t, many, adscodec.ErrUnsupportedType)
		if n := c.Stats().Handles; n != 0 {
			t.Error(n, "handles")
		}
	})
}
