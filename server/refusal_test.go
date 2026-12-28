// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// The application chooses the return code of a write that a symbol does not
// permit: 0x723 for a variable that the program protects, as the scenario
// "protected" of ads-interop asks. Without a choice it is 0x704.
func TestSymbolRefusal(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		const denied, busy = adscodec.CodeAccessDenied, adscodec.CodeBusy
		if err := b.AddTypes(adscodec.DataType{Name: adscodec.VariantType, DataType: 65, Size: 24},
			adscodec.DataType{Name: "ST_Log", DataType: 65, Size: 6, Members: []adscodec.DataType{
				{Name: "count", Type: "INT", DataType: 2, Size: 2}, {Name: "note", Type: "INT", DataType: 2, Offset: 2, Size: 2}, {Name: "state", Type: "INT", DataType: 2, Offset: 4, Size: 2}}}); err != nil {
			t.Fatal(err)
		}
		for _, s := range []server.Symbol{
			{Name: "Main.active", Type: "DINT", Refusal: denied, Data: []byte{1, 2, 3, 4}},
			{Name: "Main.plain", Type: "DINT"},
			{Name: "Main.log", Type: "ST_Log", Refusal: denied},
			{Name: "Main.log.note", Type: "INT", Writable: true},
			{Name: "Main.log.state", Type: "INT", Refusal: busy},
			{Name: "Main.any", Type: adscodec.VariantType, Refusal: denied},
		} {
			if err := b.AddSymbol(s); err != nil {
				t.Fatal(s.Name, err)
			}
		}
		d, ctx := dial(t, b), t.Context()
		at := func(name string) uint32 {
			t.Helper()
			s, err := d.Symbol(ctx, name)
			if err != nil || s.Flags&adscodec.SymbolFlagReadOnly == 0 != (name == "Main.log.note") {
				t.Fatalf("%s: %+v, %v", name, s, err)
			}
			return s.Offset
		}
		active, plain, log := at("Main.active"), at("Main.plain"), at("Main.log")
		at("Main.log.note")

		// By address, by handle, and as an item of a sum: the same code.
		code(t, "by address", d.Write(ctx, server.SymbolGroup, active, []byte{9, 9, 9, 9}), denied)
		code(t, "a part of it", d.Write(ctx, server.SymbolGroup, active+1, []byte{9}), denied)
		h, err := d.Open(ctx, "Main.active")
		if err != nil {
			t.Fatal(err)
		}
		code(t, "by handle", h.Write(ctx, []byte{9, 9, 9, 9}), denied)
		got, err := d.SumWrite(ctx, []adscodec.WriteRequest{wr(server.SymbolGroup, active, []byte{9, 9, 9, 9}), wr(server.SymbolGroup, plain, []byte{9, 9, 9, 9}), wr(server.SymbolGroup, log+2, []byte{7, 0})})
		same(t, "sum", got, err, fail(denied), fail(adscodec.CodeInvalidAccess), res{})
		// On the wire, in the answer to a Write: 0x723.
		answer, err := d.ReadWrite(ctx, adscodec.GroupSumWrite, 1, 4, mustSumWrite(t, wr(server.SymbolGroup, active, []byte{9})))
		if err != nil || hex.EncodeToString(answer) != "23070000" {
			t.Errorf("%x, %v", answer, err)
		}
		if v, _ := b.Value("Main.active"); hex.EncodeToString(v) != "01020304" {
			t.Errorf("%x", v)
		}

		// The innermost symbol decides, with its own code, and a member before its structure.
		code(t, "its own bytes", d.Write(ctx, server.SymbolGroup, log, make([]byte, 2)), denied)
		code(t, "the whole, with a member that refuses", d.Write(ctx, server.SymbolGroup, log, make([]byte, 6)), busy)
		code(t, "a member with another code", d.Write(ctx, server.SymbolGroup, log+4, []byte{1, 0}), busy)
		code(t, "from the writable member on", d.Write(ctx, server.SymbolGroup, log+2, make([]byte, 4)), busy)
		if v, _ := b.Value("Main.log"); hex.EncodeToString(v) != "000007000000" {
			t.Errorf("%x", v)
		}

		// The value of a VARIANT.
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		code(t, "variant", client.WriteVariant(ctx, types, "Main.any", adscodec.Variant{}), denied)

		// A handler chooses its code by returning it.
		refuse := func(context.Context, server.Request) ([]byte, error) { return nil, denied }
		read := func(context.Context, server.Request) ([]byte, error) { return []byte{1, 0}, nil }
		if err := b.HandleSymbol("Main.pump.speed", "INT", read, refuse); err != nil {
			t.Fatal(err)
		}
		p, err := d.Open(ctx, "Main.pump.speed")
		if err != nil {
			t.Fatal(err)
		}
		code(t, "a handler", p.Write(ctx, []byte{2, 0}), denied)
	})
}

func mustSumWrite(t *testing.T, items ...adscodec.WriteRequest) []byte {
	t.Helper()
	b, err := adscodec.AppendSumWriteRequest(nil, items)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Only a documented error of a device is a refusal, and only of a symbol that
// clients cannot write.
func TestSymbolRefusalChecked(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		for name, s := range map[string]server.Symbol{
			"writable":           {Type: "INT", Writable: true, Refusal: adscodec.CodeAccessDenied},
			"no error":           {Type: "INT", Refusal: adscodec.ReturnCode(0x7FE)},
			"not of a device":    {Type: "INT", Refusal: adscodec.ReturnCode(6)},
			"of a client":        {Type: "INT", Refusal: adscodec.ReturnCode(0x745)},
			"beyond the devices": {Type: "INT", Refusal: adscodec.ReturnCode(0x1000)},
		} {
			s.Name = "Main.x"
			if err := b.AddSymbol(s); !errors.Is(err, server.ErrSymbol) {
				t.Errorf("%s: %v", name, err)
			}
		}
		for _, c := range []adscodec.ReturnCode{adscodec.CodeAccessDenied, adscodec.CodeInvalidAccess, adscodec.CodeBusy, adscodec.CodeInvalidState} {
			if !c.Documented() {
				t.Error(c)
			}
		}
		if adscodec.ReturnCode(0x7FE).Documented() || !adscodec.CodeOK.Documented() {
			t.Error("0x7FE is in no table, and 0 is")
		}
	})
}
