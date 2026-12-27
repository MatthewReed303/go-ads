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
