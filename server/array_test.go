// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/server"
)

// A symbol that is an array has the data type ID of its elements, as in the symbol
// tables of TwinCAT 3 (testdata/captures/dsian/unknown_twincat3_symbols.pcap has
// MAIN.arBytes, an ARRAY [0..1023] OF BYTE, with 17). pyads has no type for 65.
func TestArraySymbolDataType(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		dim := func(n uint32) []adscodec.Dimension { return []adscodec.Dimension{{Length: n}} }
		if err := b.AddTypes(
			adscodec.DataType{Name: "ARRAY [0..9] OF INT", Type: "INT", DataType: 2, Size: 20, Dimensions: dim(10)},
			// What the entry of the array says is not what counts: the elements are.
			adscodec.DataType{Name: "ARRAY [0..1,0..2] OF LREAL", Type: "LREAL", DataType: 65, Size: 48, Dimensions: []adscodec.Dimension{{Length: 2}, {Length: 3}}},
			adscodec.DataType{Name: "ARRAY [0..1] OF STRING(7)", Type: "STRING(7)", Size: 16, Dimensions: dim(2)},
			adscodec.DataType{Name: "AMSNETID", Type: "BYTE", DataType: 17, Size: 6, Dimensions: dim(6)},
			adscodec.DataType{Name: "ARRAY [0..1] OF AMSNETID", Type: "AMSNETID", DataType: 65, Size: 12, Dimensions: dim(2)},
			adscodec.DataType{Name: "E_State", Type: "INT", DataType: 2, Size: 2, Enum: []adscodec.EnumValue{{Name: "Off", Value: 0}}},
			adscodec.DataType{Name: "ARRAY [0..1] OF E_State", Type: "E_State", DataType: 65, Size: 4, Dimensions: dim(2)},
			adscodec.DataType{Name: "ST_In", DataType: 65, Size: 4},
			adscodec.DataType{Name: "ARRAY [0..1] OF ST_In", Type: "ST_In", DataType: 65, Size: 8, Dimensions: dim(2)},
			adscodec.DataType{Name: "ST_Plain", Size: 4},
			adscodec.DataType{Name: "ARRAY [0..1] OF ST_Plain", Type: "ST_Plain", Size: 8, Dimensions: dim(2)},
			adscodec.DataType{Name: "ARRAY [0..1] OF ST_Gone", Type: "ST_Gone", DataType: 2, Size: 8, Dimensions: dim(2)},
		); err != nil {
			t.Fatal(err)
		}
		d, ctx := dial(t, b), t.Context()
		for typ, want := range map[string]uint32{
			"ARRAY [0..9] OF INT": 2, "ARRAY [0..1,0..2] OF LREAL": 5, "ARRAY [0..1] OF STRING(7)": 30, "AMSNETID": 17, "ARRAY [0..1] OF AMSNETID": 17,
			"ARRAY [0..1] OF E_State": 2, "ARRAY [0..1] OF ST_In": 65, "ARRAY [0..1] OF ST_Plain": 65, "ARRAY [0..1] OF ST_Gone": 65, "E_State": 2, "ST_In": 65, "ST_Plain": 65, "ST_Unknown": 65,
		} {
			name := fmt.Sprintf("Main.a%d", len(typ)*100+int(want))
			sym := server.Symbol{Name: name, Type: typ}
			if typ == "ST_Unknown" {
				sym.Size = 3
			}
			if err := b.AddSymbol(sym); err != nil {
				t.Fatal(typ, err)
			}
			if s, err := d.Symbol(ctx, name); err != nil || s.DataType != want {
				t.Errorf("%s: data type %d, %v; want %d", typ, s.DataType, err, want)
			}
		}
		// Beside the recorded entry of MAIN.arBytes, field for field. Size, data type, the
		// lengths and both names are the same bytes. The device has another address, the
		// flags 0x108 for the GUID of the type, and that GUID behind the comment, which this
		// server does not send. So the size is that of the whole array, and the type name
		// the array's: AdsLib's tool, which decides by the data type alone, prints the
		// first element of such an array from this server as it would from that device.
		recorded, _ := hex.DecodeString("580000004040000038e205000004000011000000080100000c00170000004d41494e2e61724279746573004152524159205b302e2e313032335d204f4620425954450000b57641644373e00203c9ff0afc139b1d00000000")
		if err := b.AddTypes(adscodec.DataType{Name: "ARRAY [0..1023] OF BYTE", Type: "BYTE", DataType: 17, Size: 1024, Dimensions: dim(1024)}); err != nil {
			t.Fatal(err)
		}
		if err := b.AddSymbol(server.Symbol{Name: "MAIN.arBytes", Type: "ARRAY [0..1023] OF BYTE"}); err != nil {
			t.Fatal(err)
		}
		entry, err := d.ReadWrite(ctx, adscodec.GroupInfoByNameEx, 0, 1000, []byte("MAIN.arBytes\x00"))
		if err != nil || len(entry) != 68 || !bytes.Equal(entry[12:20], recorded[12:20]) || !bytes.Equal(entry[24:68], recorded[24:68]) {
			t.Errorf("%x, %v\nrecorded %x", entry, err, recorded[:68])
		}
		// On the wire: the data type is behind the size, in the answer to 0xF009.
		if err := b.AddSymbol(server.Symbol{Name: "Main.list", Type: "ARRAY [0..9] OF INT"}); err != nil {
			t.Fatal(err)
		}
		got, err := d.ReadWrite(ctx, adscodec.GroupInfoByNameEx, 0, 1000, []byte("Main.list\x00"))
		if err != nil || len(got) < 20 || hex.EncodeToString(got[12:20]) != "1400000002000000" {
			t.Errorf("%x, %v", got, err)
		}
	})
}
