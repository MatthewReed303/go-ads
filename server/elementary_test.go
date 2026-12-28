// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// entryOf returns the bytes of the entry with a name in an encoded type table.
func entryOf(t *testing.T, table []byte, name string) []byte {
	t.Helper()
	for len(table) > 0 {
		n := binary.LittleEndian.Uint32(table)
		e, _, err := adscodec.ParseDataType(table)
		if err != nil {
			t.Fatal(err)
		}
		if e.Name == name {
			return table[:n]
		}
		table = table[n:]
	}
	return nil
}

// The type table lists the elementary types that symbols and types name, as a
// TwinCAT 3 device and Beckhoff's .NET server do: an entry with the name, the data
// type ID and the size. The .NET client reads an LWORD as bytes without it (the
// cases decode.lword and encode.lword of ads-interop).
func TestElementaryTypes(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		d, ctx := dial(t, b), t.Context()
		const (
			dint    = "31000000010000000000000000000000040000000000000003000000010000000400000000000000000044494e54000000"
			integer = "300000000100000000000000000000000200000000000000020000000100000003000000000000000000494e54000000"
			text    = "360000000100000000000000000000000a000000000000001e00000001000000090000000000000000005354" + "52494e47283929000000"
			lword   = "3200000001000000000000000000000008000000000000001500000001000000050000000000000000004c574f5244000000"
		)
		table := func() string {
			t.Helper()
			info, err := d.Read(ctx, adscodec.GroupUploadInfo2, 0, 24)
			if err != nil {
				t.Fatal(err)
			}
			got, err := d.Read(ctx, adscodec.GroupTypeUpload, 0, int(binary.LittleEndian.Uint32(info[12:])))
			if err != nil {
				t.Fatal(err)
			}
			if all, err := adscodec.ParseDataTypes(got, binary.LittleEndian.Uint32(info[8:])); err != nil {
				t.Errorf("%d types: %v, %v", binary.LittleEndian.Uint32(info[8:]), all, err)
			}
			return hex.EncodeToString(got)
		}
		// Those of the symbols, in the order of their names. ST_X is not described at all.
		if got := table(); got != dint+integer+text {
			t.Errorf("%s", got)
		}
		// Byte for byte what Beckhoff's .NET server lists for the same types.
		theirs, err := os.ReadFile("../adscodec/testdata/types/beckhoff-dotnet_symbolic-server-8.0.123_type-upload.bin")
		if err != nil {
			t.Fatal(err)
		}
		for name, own := range map[string]string{"DINT": dint, "INT": integer} {
			if got := hex.EncodeToString(entryOf(t, theirs, name)); got != own {
				t.Errorf("%s: the .NET server has %s", name, got)
			}
		}

		byName := func(name string) ([]byte, error) {
			return d.ReadWrite(ctx, adscodec.GroupTypeByName, 0, 1000, append([]byte(name), 0))
		}
		for _, name := range []string{"INT", "int", " Int "} {
			if got, err := byName(name); err != nil || hex.EncodeToString(got) != integer {
				t.Errorf("%q: %x, %v", name, got, err)
			}
		}
		// A type that nothing names is not listed, and not found.
		for _, name := range []string{"LWORD", "ST_X", "ZZZ", ""} {
			_, err := byName(name)
			code(t, name, err, adscodec.CodeSymbolNotFound)
		}
		if err := b.AddSymbol(server.Symbol{Name: "Main.bits", Type: "lword", Writable: true}); err != nil {
			t.Fatal(err)
		}
		if got, err := byName("LWORD"); err != nil || hex.EncodeToString(got) != lword {
			t.Errorf("%x, %v", got, err)
		}
		if got := table(); got != dint+integer+lword+text {
			t.Errorf("%s", got)
		}

		// Of a base type, of members, and of the values of methods.
		pump := adscodec.DataType{Name: "FB_Pump", DataType: 65, Size: 16, Members: []adscodec.DataType{{Name: "speed", Type: "LREAL", DataType: 5, Size: 8}, {Name: "on", Type: "BOOL", DataType: 33, Offset: 8, Size: 1}},
			Methods: []adscodec.Method{{Name: "Run", ReturnType: "UDINT", ReturnSize: 4, ReturnAlign: 4, ReturnDataType: 19, Parameters: []adscodec.Parameter{{Name: "by", Type: "SINT", Size: 1, Align: 1, DataType: 16}}}}}
		if err := b.AddTypes(pump, adscodec.DataType{Name: "T_Level", Type: "UINT", DataType: 18, Size: 2}); err != nil {
			t.Fatal(err)
		}
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range types.List() {
			names = append(names, e.Name)
			if _, err := adscodec.DataTypeID(e.Name); err == nil && (e.Flags != adscodec.TypeFlagDataType || len(e.Members) != 0 || e.Type != "") {
				t.Errorf("%+v", e)
			}
		}
		if got := strings.Join(names, " "); got != "FB_Pump T_Level BOOL DINT INT LREAL LWORD SINT STRING(9) UDINT UINT" {
			t.Error(got)
		}
		// The client takes such an entry for the elementary type, and not for a structure.
		if err := b.SetValue("Main.bits", []byte{1, 0, 0, 0, 0, 0, 0, 0x80}); err != nil {
			t.Fatal(err)
		}
		if v, err := client.Read[any](ctx, types, "Main.bits"); err != nil || v != uint64(1<<63|1) {
			t.Errorf("%v, %v", v, err)
		}

		// An entry of the application takes the place of the one that the server made.
		own := adscodec.DataType{Name: "INT", DataType: 2, Size: 2, Comment: "of the application"}
		if err := b.AddTypes(own); err != nil {
			t.Fatal(err)
		}
		got, err := byName("int")
		if e, _, _ := adscodec.ParseDataType(got); err != nil || e.Comment != own.Comment {
			t.Errorf("%+v, %v", e, err)
		}
		if n := strings.Count(table(), hex.EncodeToString([]byte("\x00INT\x00"))); n != 1 {
			t.Errorf("%d entries INT", n)
		}

		// Of a symbol of the application, as long as there is one.
		read := func(context.Context, server.Request) ([]byte, error) { return make([]byte, 8), nil }
		if err := b.HandleSymbol("Main.pump.since", "LDT", read, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := byName("LDT"); err != nil {
			t.Error(err)
		}
		if err := b.HandleSymbol("Main.pump.since", "", nil, nil); err != nil {
			t.Fatal(err)
		}
		_, err = byName("LDT")
		code(t, "removed", err, adscodec.CodeSymbolNotFound)
	})
}

// The entries that the server makes count for the limit of the type table.
func TestElementaryTypesFit(t *testing.T) {
	run(t, []server.Option{server.WithLimits(server.Limits{FrameData: 1200})}, func(t *testing.T, b *bench) {
		var members []adscodec.DataType
		for i := range 5 {
			members = append(members, adscodec.DataType{Name: fmt.Sprintf("m%d", i), Type: fmt.Sprintf("STRING(%d)", 10+i), DataType: 30, Offset: uint32(i), Size: 1})
		}
		// The names of five more types: their entries do not fit.
		err := b.AddTypes(adscodec.DataType{Name: "ST_Wide", DataType: 65, Size: 64, Members: members})
		if !errors.Is(err, server.ErrType) || !strings.Contains(err.Error(), "too large for a frame") {
			t.Fatal(err)
		}
		if err := b.AddTypes(adscodec.DataType{Name: "ST_Wide", DataType: 65, Size: 64, Members: members[:2]}); err != nil {
			t.Fatal(err)
		}
		// Up to ten bytes below the limit, which is half a frame.
		d := dial(t, b)
		info, err := d.Read(t.Context(), adscodec.GroupUploadInfo2, 0, 24)
		if err != nil {
			t.Fatal(err)
		}
		fill := adscodec.DataType{Name: "ST_Fill", DataType: 65, Size: 1}
		empty, _ := adscodec.CodePage(0).AppendDataType(nil, fill)
		fill.Comment = strings.Repeat("c", 600-10-int(binary.LittleEndian.Uint32(info[12:]))-len(empty))
		if err := b.AddTypes(fill); err != nil {
			t.Fatal(err)
		}
		if err := b.AddSymbol(server.Symbol{Name: "Main.more", Type: "LTIME"}); !errors.Is(err, server.ErrSymbol) || !strings.Contains(err.Error(), "too large for a frame") {
			t.Error(err)
		}
		read := func(context.Context, server.Request) ([]byte, error) { return nil, nil }
		if err := b.HandleSymbol("Main.more", "LTIME", read, nil); !errors.Is(err, server.ErrSymbol) || !strings.Contains(err.Error(), "too large for a frame") {
			t.Error(err)
		}
		// Nothing of them is left.
		_, err = d.ReadWrite(t.Context(), adscodec.GroupTypeByName, 0, 1000, []byte("LTIME\x00"))
		code(t, "refused", err, adscodec.CodeSymbolNotFound)
		_, err = d.ReadWrite(t.Context(), adscodec.GroupHandleByName, 0, 4, []byte("Main.more\x00"))
		code(t, "refused", err, adscodec.CodeSymbolNotFound)
	})
}
