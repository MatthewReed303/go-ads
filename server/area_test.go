// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

func TestAreas(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		for _, s := range []server.Symbol{{Name: "M.a", Type: "WORD", Writable: true}, {Name: "M.b", Type: "WORD"}} {
			if err := b.AddSymbol(s); err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range []uint32{0, 0x4050} { // next to those of the areas
			if err := b.HandleRead(id, func(context.Context, server.Request) ([]byte, error) { return []byte{42}, nil }); err != nil {
				t.Fatal(err)
			}
		}
		for group, writable := range map[uint32]bool{adscodec.GroupRetain: true, adscodec.GroupInput: false, adscodec.GroupOutput: true} {
			if err := b.AddArea(group, 8, writable); err != nil {
				t.Fatal(err)
			}
		}
		d, ctx := dial(t, b), t.Context()
		word, err := d.Symbol(ctx, "M.a") // behind the symbols that every test has
		if err != nil {
			t.Fatal(err)
		}
		at := func(format string, after uint32) string { return fmt.Sprintf(format, word.Offset+after) }

		for address, data := range map[string][]byte{"%QD4": {1, 2, 3, 4}, "%QX0.6": {1}, at("%%MB%d", 1): {0x80}, at("%%MX%d.1", 0): {1}} {
			if err := d.WriteAddress(ctx, address, data); err != nil {
				t.Errorf("%s: %v", address, err)
			}
			if got, err := d.ReadAddress(ctx, address); err != nil || !bytes.Equal(got, data) {
				t.Errorf("%s: %x, %v", address, got, err)
			}
		}
		if got, err := client.Read[uint16](ctx, d, "M.a"); err != nil || got != 0x8002 {
			t.Errorf("%x, %v", got, err)
		}
		if err := d.WriteAddress(ctx, at("%%MX%d.1", 0), []byte{0}); err != nil {
			t.Error(err)
		}
		if got, err := b.Value("M.a"); err != nil || !bytes.Equal(got, []byte{0, 0x80}) {
			t.Errorf("%x, %v", got, err)
		}
		whole, err := d.ReadAddress(ctx, "%QL0")
		if err != nil || !bytes.Equal(whole, []byte{0x40, 0, 0, 0, 1, 2, 3, 4}) {
			t.Errorf("%x, %v", whole, err)
		}
		if err := d.Write(ctx, adscodec.GroupRetain, 7, []byte{9}); err != nil {
			t.Error(err)
		}
		for group, want := range map[uint32]uint32{adscodec.GroupMemorySize: word.Offset + 4, adscodec.GroupRetainSize: 8, adscodec.GroupInputSize: 8} {
			if n, err := d.AreaSize(ctx, group); err != nil || n != want {
				t.Errorf("%#x: %d, %v", group, n, err)
			}
		}

		for _, id := range []uint32{0, 0x4050} {
			if got, err := d.Read(ctx, id, 0, 1); err != nil || !bytes.Equal(got, []byte{42}) {
				t.Errorf("%#x: %x, %v", id, got, err)
			}
		}

		// What the device changes in the image reaches a client that reads or watches.
		in, err := adscodec.ParseAddress("%IX1.3")
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan []byte, 8)
		sub, err := d.Subscribe(ctx, client.SubscribeRequest{Group: in.Group, Offset: in.Offset, Length: in.Size, Mode: adscodec.TransOnChange, Cycle: time.Millisecond}, func(s client.Sample) { got <- s.Data })
		if err != nil {
			t.Fatal(err)
		}
		if v := <-got; !bytes.Equal(v, []byte{0}) {
			t.Errorf("%x", v)
		}
		if err := b.SetValueAt(in, []byte{1}); err != nil {
			t.Error(err)
		}
		if v := <-got; !bytes.Equal(v, []byte{1}) {
			t.Errorf("%x", v)
		}
		if err := sub.Unsubscribe(ctx); err != nil {
			t.Error(err)
		}
		if v, err := b.ValueAt(adscodec.Address{Group: adscodec.GroupInput, Offset: 0x1F401, Size: 1}); err != nil || !bytes.Equal(v, []byte{8}) {
			t.Errorf("%x, %v", v, err)
		}

		code(t, "an input", d.WriteAddress(ctx, "%IB0", []byte{1}), adscodec.CodeInvalidAccess)
		code(t, "a bit of a symbol that cannot be written", d.WriteAddress(ctx, at("%%MX%d.0", 2), []byte{1}), adscodec.CodeInvalidAccess)
		_, err = d.ReadAddress(ctx, "%QB8")
		code(t, "behind the area", err, adscodec.CodeInvalidIndexOffset)
		_, err = d.ReadAddress(ctx, "%QW7")
		code(t, "over its end", err, adscodec.CodeInvalidSize)
		_, err = d.Read(ctx, adscodec.GroupOutput, 0, 1)
		code(t, "before it", err, adscodec.CodeInvalidIndexOffset)
		_, err = d.Read(ctx, adscodec.GroupOutputBit, 0x1F4000, 2)
		code(t, "two bits", err, adscodec.CodeInvalidSize)
		_, err = d.Read(ctx, adscodec.GroupData, 0, 1)
		code(t, "of no area", err, adscodec.CodeInvalidIndexGroup)
		_, err = d.Read(ctx, adscodec.GroupDataBit0, 0, 1)
		code(t, "a bit of no area", err, adscodec.CodeInvalidIndexGroup)
		h, err := d.Open(ctx, "M.a")
		if err != nil {
			t.Fatal(err)
		}
		code(t, "nothing by handle", h.Write(ctx, nil), adscodec.CodeInvalidSize)
		if err := h.Close(ctx); err != nil {
			t.Error(err)
		}
		code(t, "nothing", d.Write(ctx, adscodec.GroupOutput, 0x3E800, nil), adscodec.CodeInvalidSize)
		_, err = d.Read(ctx, adscodec.GroupMemorySize, 1, 4)
		code(t, "the size at another offset", err, adscodec.CodeInvalidIndexOffset)
		_, err = d.AreaSize(ctx, adscodec.GroupDataSize)
		code(t, "no such area", err, adscodec.CodeInvalidIndexGroup)

		for name, err := range map[string]error{
			"not an address":     d.WriteAddress(ctx, "%Z1", nil),
			"too few bytes":      d.WriteAddress(ctx, "%MW0", []byte{1}),
			"read, no address":   func() error { _, err := d.ReadAddress(ctx, "M0"); return err }(),
			"size of no area":    func() error { _, err := d.AreaSize(ctx, adscodec.GroupMemory); return err }(),
			"a cancelled client": d.WriteAddress(ended(ctx), "%MB0", []byte{1}),
		} {
			if !errors.Is(err, client.ErrNotSent) {
				t.Errorf("%s: %v", name, err)
			}
		}
		for name, a := range map[string]adscodec.Address{"group": {Group: 1, Size: 1}, "size": {Group: adscodec.GroupMemory, Size: -1}, "place": {Group: adscodec.GroupMemory, Offset: 99, Size: 1}} {
			if _, err := b.ValueAt(a); err == nil {
				t.Errorf("%s: a value", name)
			}
			if err := b.SetValueAt(a, nil); err == nil {
				t.Errorf("%s: set", name)
			}
		}
		// The data have an index group for each bit of a byte.
		if err := b.AddArea(adscodec.GroupData, 4, true); err != nil {
			t.Fatal(err)
		}
		if bit, ok := (adscodec.Address{Group: adscodec.GroupData, Offset: 3, Size: 1}).Bit(7); !ok || d.Write(ctx, bit.Group, bit.Offset, []byte{1}) != nil {
			t.Error(bit, ok)
		}
		if got, err := d.Read(ctx, adscodec.GroupData, 0, 4); err != nil || !bytes.Equal(got, []byte{0, 0, 0, 0x80}) {
			t.Errorf("%x, %v", got, err)
		}
		if got, err := d.Read(ctx, adscodec.GroupDataBit0+7, 3, 1); err != nil || !bytes.Equal(got, []byte{1}) {
			t.Errorf("%x, %v", got, err)
		}
		if err := b.SetValueAt(in, nil); err == nil {
			t.Error("a bit without a value")
		}
	})
}

func TestAddAreaRefused(t *testing.T) {
	s, err := server.New(plc)
	if err != nil {
		t.Fatal(err)
	}
	none := func(context.Context, server.Request) ([]byte, error) { return nil, nil }
	if err := s.HandleRead(adscodec.GroupRetainSize, none); err != nil {
		t.Fatal(err)
	}
	if err := s.AddArea(adscodec.GroupData, 4, false); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"that of the symbols": s.AddArea(adscodec.GroupMemory, 4, false),
		"bits":                s.AddArea(adscodec.GroupInputBit, 4, false),
		"no area":             s.AddArea(1, 4, false),
		"no bytes":            s.AddArea(adscodec.GroupInput, 0, false),
		"with a handler":      s.AddArea(adscodec.GroupRetain, 4, false),
		"twice":               s.AddArea(adscodec.GroupData, 4, false),
		"handler of an area":  s.HandleChange(adscodec.GroupData, none),
		"handler of a bit":    s.HandleRead(adscodec.GroupDataBit0+7, none),
		"handler of a size":   s.HandleRead(adscodec.GroupMemorySize, none),
		"handler of a symbol": s.HandleRead(adscodec.GroupValueByName, none),
	} {
		if err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if err := s.HandleChange(adscodec.GroupOutputClear, none); err != nil {
		t.Error(err)
	}
}

// A bit of a structure by its name: the entry, the handle, a sum and a subscription.
func TestBitMember(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		bit := func(name string, at uint32) adscodec.DataType {
			return adscodec.DataType{Name: name, Type: "BIT", DataType: 33, Offset: at, Size: 1, Flags: adscodec.TypeFlagBitValues}
		}
		if err := b.AddTypes(adscodec.DataType{Name: "ST_Bits", DataType: 65, Size: 2, Members: []adscodec.DataType{bit("a", 0), bit("b", 9)}}); err != nil {
			t.Fatal(err)
		}
		for _, s := range []server.Symbol{{Name: "M.x", Type: "INT"}, {Name: "M.bits", Type: "ST_Bits", Writable: true, Data: []byte{0xFE, 0xFD}}} {
			if err := b.AddSymbol(s); err != nil {
				t.Fatal(err)
			}
		}
		d, ctx := dial(t, b), t.Context()
		whole, err := d.Symbol(ctx, "M.bits")
		if err != nil {
			t.Fatal(err)
		}
		s, err := d.Symbol(ctx, "M.bits.b")
		if err != nil || s.Group != adscodec.GroupMemoryBit || s.Offset != 8*whole.Offset+9 || s.Size != 1 || s.Flags&adscodec.SymbolFlagBitValue == 0 {
			t.Fatalf("%+v, %v", s, err)
		}
		if err := client.Write(ctx, d, "M.bits.b", true); err != nil {
			t.Error(err)
		}
		if err := client.WriteMany(ctx, d, []string{"M.bits.a"}, []bool{true}); err != nil {
			t.Error(err)
		}
		if got, err := b.Value("M.bits"); err != nil || !bytes.Equal(got, []byte{0xFF, 0xFF}) {
			t.Errorf("%x, %v", got, err)
		}
		if err := b.SetValue("M.bits.b", []byte{0}); err != nil {
			t.Error(err)
		}
		if got, err := client.ReadMany[bool](ctx, d, []string{"M.bits.a", "M.bits.b"}); err != nil || !got[0] || got[1] {
			t.Error(got, err)
		}
		if got, err := d.ReadByName(ctx, "M.bits.a", 1); err != nil || !bytes.Equal(got, []byte{1}) {
			t.Errorf("%x, %v", got, err)
		}
		v, err := client.Open[bool](ctx, d, "M.bits.b")
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan client.TypedSample[bool], 8)
		sub, err := v.Subscribe(ctx, client.SubscribeRequest{Mode: adscodec.TransOnChange, Cycle: time.Millisecond}, func(s client.TypedSample[bool]) { got <- s })
		if err != nil {
			t.Fatal(err)
		}
		if s := <-got; s.Err != nil || s.Value {
			t.Errorf("%+v", s)
		}
		if err := v.Write(ctx, true); err != nil {
			t.Error(err)
		}
		if s := <-got; s.Err != nil || !s.Value {
			t.Errorf("%+v", s)
		}
		if err := errors.Join(sub.Unsubscribe(ctx), v.Close(ctx)); err != nil {
			t.Error(err)
		}
	})
}

// A client can ask for no bytes of a bit, in every way that leads to one.
func TestNothingOfBit(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		if err := b.AddTypes(adscodec.DataType{Name: "ST_Bit", DataType: 65, Size: 1, Members: []adscodec.DataType{{Name: "x", Type: "BIT", DataType: 33, Offset: 3, Size: 1, Flags: adscodec.TypeFlagBitValues}}}); err != nil {
			t.Fatal(err)
		}
		if err := b.AddSymbol(server.Symbol{Name: "M.b", Type: "ST_Bit"}); err != nil {
			t.Fatal(err)
		}
		d, ctx := dial(t, b), t.Context()
		name := []byte("M.b.x\x00")
		if got, err := d.ReadWrite(ctx, adscodec.GroupValueByName, 0, 0, name); err != nil || len(got) != 0 {
			t.Errorf("by name: %x, %v", got, err)
		}
		h, err := d.OpenHandle(ctx, "M.b.x")
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close(ctx)
		item := rd(adscodec.GroupValueByHandle, 1, 0)
		if got, err := d.Read(ctx, item.Group, item.Offset, 0); err != nil || len(got) != 0 {
			t.Errorf("by handle: %x, %v", got, err)
		}
		for _, group := range []uint32{adscodec.GroupSumRead, adscodec.GroupSumReadEx, adscodec.GroupSumReadEx2} {
			if got, err := d.ReadWrite(ctx, group, 1, 100, item.Append(nil)); err != nil || !bytes.Equal(got, make([]byte, len(got))) || len(got) > 8 {
				t.Errorf("%#x: %x, %v", group, got, err)
			}
		}
		if got, err := d.ReadWrite(ctx, adscodec.GroupSumRead, 0, 0, item.Append(nil)); err != nil || len(got) != 0 {
			t.Errorf("without results: %x, %v", got, err)
		}
		request, err := rw(adscodec.GroupValueByName, 0, 0, name).Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := d.ReadWrite(ctx, adscodec.GroupSumReadWrite, 1, 8, request); err != nil || !bytes.Equal(got, make([]byte, 8)) {
			t.Errorf("read-write: %x, %v", got, err)
		}
	})
}
