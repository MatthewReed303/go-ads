// SPDX-License-Identifier: MIT

package server_test

import (
	"errors"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// typed is a value that a client writes with a Go type, the bytes that the device has
// afterwards, and what a client reads then: with the same Go type, and without one.
type typed[T any] struct {
	name  string
	value T
	bytes []byte
	plain any // what Read[any] gives
	back  *T  // what Read[T] gives, when that is more than the value: every member of a union
}

// through writes the value with its Go type, compares the bytes of the device and those of
// the variable next to it, and reads it back in both ways. A subscription with the Go type
// gets the value as well.
func through[T any](t *testing.T, b *bench, d *client.Device, c typed[T]) {
	t.Helper()
	ctx := t.Context()
	v, err := client.Open[T](ctx, d, c.name)
	if err != nil {
		t.Errorf("%s: %v", c.name, err)
		return
	}
	want := c.value
	if c.back != nil {
		want = *c.back
	}
	var got []client.TypedSample[T] // read when the handlers are idle
	sub, err := v.Subscribe(ctx, client.SubscribeRequest{Mode: adscodec.TransOnChange}, func(s client.TypedSample[T]) { got = append(got, s) })
	if err != nil {
		t.Errorf("%s: %v", c.name, err)
		return
	}
	time.Sleep(time.Second)
	synctest.Wait()
	before := len(got) // the value at the start
	if err := v.Write(ctx, c.value); err != nil {
		t.Errorf("%s: %v", c.name, err)
		return
	}
	holds(t, b, c.name, c.bytes...)
	holds(t, b, "Main.guard", 0xA5, 0x5A)
	if back, err := v.Read(ctx); err != nil || !reflect.DeepEqual(back, want) {
		t.Errorf("%s: %v, %v, want %v", c.name, back, err, want)
	}
	if back, err := client.Read[any](ctx, d, c.name); err != nil || !reflect.DeepEqual(back, c.plain) {
		t.Errorf("%s without a Go type: %#v, %v, want %#v", c.name, back, err, c.plain)
	}
	time.Sleep(time.Second)
	synctest.Wait()
	if len(got) != before+1 || got[before].Err != nil || !reflect.DeepEqual(got[before].Value, want) || got[before].Lost != 0 {
		t.Errorf("%s: the subscription got %+v", c.name, got[before:])
	}
	if err := errors.Join(sub.Unsubscribe(ctx), v.Close(ctx)); err != nil {
		t.Error(c.name, err)
	}
}

// refused writes a value that the type cannot hold: nothing is sent, and the device keeps
// what it has.
func refused[T any](t *testing.T, b *bench, d *client.Device, name string, value T, why error) {
	t.Helper()
	before, _ := b.Value(name)
	v, err := client.Open[T](t.Context(), d, name)
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return
	}
	synctest.Wait()
	opened := b.Stats().Requests
	if err := v.Write(t.Context(), value); !errors.Is(err, why) {
		t.Errorf("%s with %v: %v, want %v", name, value, err, why)
	}
	synctest.Wait()
	if got := b.Stats().Requests; got != opened {
		t.Errorf("%s with %v: %d requests reached the device", name, value, got-opened)
	}
	holds(t, b, name, before...)
	if err := v.Close(t.Context()); err != nil {
		t.Error(err)
	}
}

// TestTypedValues has a client and a device for the types that only the codec and other
// implementations had: wide strings, the long times and dates, a subrange, an array of
// arrays, a union and an interface pointer.
func TestTypedValues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := empty(t)
		grid, row := "ARRAY [1..2] OF ARRAY [0..2] OF INT", "ARRAY [0..2] OF INT"
		err := b.AddTypes(
			adscodec.DataType{Name: "INT (1..5)", Type: "INT", DataType: 2, Size: 2},
			adscodec.DataType{Name: row, Type: "INT", DataType: 2, Size: 6, Dimensions: []adscodec.Dimension{{Lower: 0, Length: 3}}},
			adscodec.DataType{Name: grid, Type: row, DataType: 2, Size: 12, Dimensions: []adscodec.Dimension{{Lower: 1, Length: 2}}},
			adscodec.DataType{Name: "U", DataType: 65, Size: 4, Members: []adscodec.DataType{
				{Name: "whole", Type: "DWORD", DataType: 19, Size: 4}, {Name: "low", Type: "WORD", DataType: 18, Size: 2}}},
			adscodec.DataType{Name: "I_Axis", Type: "ULINT", DataType: 21, Size: 8, Flags: 1 << 10},
		)
		for _, s := range []server.Symbol{
			{Name: "Main.wide", Type: "WSTRING(5)"}, {Name: "Main.ltime", Type: "LTIME"}, {Name: "Main.ldate", Type: "LDATE"},
			{Name: "Main.ltod", Type: "LTOD"}, {Name: "Main.ldt", Type: "LDT"}, {Name: "Main.level", Type: "INT (1..5)", Data: []byte{3, 0}},
			{Name: "Main.grid", Type: grid}, {Name: "Main.union", Type: "U"}, {Name: "Main.iface", Type: "I_Axis", Data: []byte{1, 2, 3, 4, 5, 6, 7, 8}},
			{Name: "Main.guard", Type: "WORD", Data: []byte{0xA5, 0x5A}},
		} {
			s.Writable = true
			err = errors.Join(err, b.AddSymbol(s))
		}
		if err != nil {
			t.Fatal(err)
		}
		d := dial(t, b)
		day := time.Date(2262, 4, 11, 0, 0, 0, 0, time.UTC)
		moment := time.Date(2024, 2, 29, 23, 59, 59, 123456789, time.UTC)
		through(t, b, d, typed[string]{"Main.wide", "Ä€漢z", []byte{0xC4, 0, 0xAC, 0x20, 0x22, 0x6F, 'z', 0, 0, 0, 0, 0}, "Ä€漢z", nil})
		through(t, b, d, typed[time.Duration]{"Main.ltime", 36*time.Hour + time.Nanosecond, le64(uint64(36*time.Hour + time.Nanosecond)), 36*time.Hour + time.Nanosecond, nil})
		through(t, b, d, typed[time.Time]{"Main.ldate", day, le64(uint64(day.UnixNano())), day, nil})
		through(t, b, d, typed[time.Duration]{"Main.ltod", 24*time.Hour - time.Nanosecond, le64(86_399_999_999_999), 24*time.Hour - time.Nanosecond, nil})
		through(t, b, d, typed[time.Time]{"Main.ldt", moment, le64(uint64(moment.UnixNano())), moment, nil})
		through(t, b, d, typed[uint64]{"Main.ldt", 1 << 63, le64(1 << 63), uint64(1 << 63), nil}) // the other range of Beckhoff: a number
		through(t, b, d, typed[int16]{"Main.level", 5, []byte{5, 0}, int64(5), nil})
		through(t, b, d, typed[[2][3]int16]{"Main.grid", [2][3]int16{{1, 2, 3}, {-1, -2, -3}}, []byte{1, 0, 2, 0, 3, 0, 0xFF, 0xFF, 0xFE, 0xFF, 0xFD, 0xFF},
			[]any{[]any{int64(1), int64(2), int64(3)}, []any{int64(-1), int64(-2), int64(-3)}}, nil})
		through(t, b, d, typed[int16]{"Main.grid[2][1]", 7, []byte{7, 0}, int64(7), nil})
		holds(t, b, "Main.grid", 1, 0, 2, 0, 3, 0, 0xFF, 0xFF, 7, 0, 0xFD, 0xFF)
		var both any = map[string]any{"whole": uint64(0x01020304), "low": uint64(0x0304)}
		through(t, b, d, typed[any]{"Main.union", map[string]any{"whole": 0x01020304}, []byte{4, 3, 2, 1}, both, &both})

		refused[int16](t, b, d, "Main.level", 6, adscodec.ErrValue)
		refused[int16](t, b, d, "Main.level", 0, adscodec.ErrValue)
		refused(t, b, d, "Main.wide", "sixsix", adscodec.ErrValue)
		refused(t, b, d, "Main.ldate", moment, adscodec.ErrValue) // not at midnight
		refused[any](t, b, d, "Main.union", map[string]any{"whole": 1, "low": 2}, adscodec.ErrValue)
		refused[uint64](t, b, d, "Main.iface", 9, adscodec.ErrUnsupportedType)
		if v, err := client.Read[uint64](t.Context(), d, "Main.iface"); err != nil || v != 0x0807060504030201 {
			t.Errorf("the interface pointer: %#x, %v", v, err)
		}
		holds(t, b, "Main.guard", 0xA5, 0x5A)
		if list := b.Clients(); len(list) != 1 || list[0].Handles != 0 || list[0].Subscriptions != 0 {
			t.Errorf("%+v", list)
		}
	})
}

func le64(v uint64) []byte {
	b := make([]byte, 8)
	for i := range b {
		b[i] = byte(v >> (8 * i))
	}
	return b
}
