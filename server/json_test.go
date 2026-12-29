// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"runtime"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// The requests are those that Beckhoff documents for TF6020.
func TestJSON(t *testing.T) {
	run(t, []server.Option{server.WithLimits(server.Limits{FrameData: 8192})}, func(t *testing.T, b *bench) {
		var asked []byte
		answer := []byte("{\"symbol\":\"MAIN.nCounter\",\"value\":42}\x00\x00")
		if err := b.HandleChange(adscodec.GroupJSON, func(_ context.Context, r server.Request) ([]byte, error) { asked = r.Data; return answer, nil }); err != nil {
			t.Fatal(err)
		}
		d, ctx := dial(t, b, client.WithLimits(client.Limits{FrameData: 4096})), t.Context()
		got, err := d.JSON(ctx, map[string]any{"symbol": "MAIN.nCounter"})
		if err != nil || string(got) != `{"symbol":"MAIN.nCounter","value":42}` || string(asked) != "{\"symbol\":\"MAIN.nCounter\"}\x00" {
			t.Errorf("%s, %v, asked %q", got, err, asked)
		}
		asked = nil
		if _, err := d.JSON(ctx, json.RawMessage(`{"symbol":`)); !errors.Is(err, client.ErrNotSent) || !errors.Is(err, adscodec.ErrValue) || asked != nil {
			t.Error(err)
		}
		answer = []byte(`{"symbol`)
		if got, err := d.JSON(ctx, 1); !errors.Is(err, client.ErrInvalidAnswer) || got != nil {
			t.Error(got, err)
		}
	})
}

func TestJSONDocument(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		d, ctx := dial(t, b), t.Context()
		_, err := d.JSON(ctx, nil)
		code(t, "no handler", err, adscodec.CodeInvalidIndexGroup)
		_, err = d.JSONDocument(ctx, "")
		code(t, "no document", err, adscodec.CodeInvalidIndexGroup)

		var sent [][]byte
		length := binary.LittleEndian.AppendUint32(nil, 8)
		record := func(_ context.Context, r server.Request) ([]byte, error) {
			sent = append(sent, r.Data)
			return nil, nil
		}
		if err := errors.Join(
			b.HandleRead(adscodec.GroupJSONLength, func(context.Context, server.Request) ([]byte, error) { return length, nil }),
			b.HandleChange(adscodec.GroupJSONGet, func(_ context.Context, r server.Request) ([]byte, error) {
				sent = append(sent, r.Data)
				return []byte("{\"a\":1}\x00"), nil
			}),
			b.HandleChange(adscodec.GroupJSONSet, record), b.HandleChange(adscodec.GroupJSONDelete, record),
		); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"", "x"} {
			if got, err := d.JSONDocument(ctx, path); err != nil || string(got) != `{"a":1}` {
				t.Errorf("%s, %v", got, err)
			}
		}
		if err := errors.Join(d.SetJSONDocument(ctx, "x", "", []int{1}), d.DeleteJSONDocument(ctx, "", "a"), d.ClearJSONDocument(ctx)); err != nil {
			t.Error(err)
		}
		if got, want := bytes.Join(sent, []byte("|")), "\x00|x\x00|x\x00\x00[1]\x00|\x00a\x00|\x00\x00"; string(got) != want {
			t.Errorf("%q, want %q", got, want)
		}
		sent = nil
		_, zero := d.JSONDocument(ctx, "a\x00")
		for name, err := range map[string]error{"path": zero, "member": d.SetJSONDocument(ctx, "", "a\x00", 1), "number": d.SetJSONDocument(ctx, "", "", math.NaN()),
			"all": d.DeleteJSONDocument(ctx, "", ""), "delete": d.DeleteJSONDocument(ctx, "\x00", "")} {
			if !errors.Is(err, client.ErrNotSent) || !errors.Is(err, adscodec.ErrValue) {
				t.Errorf("%s: %v", name, err)
			}
		}
		length = []byte{1, 2}
		if _, err := d.JSONDocument(ctx, ""); !errors.Is(err, client.ErrInvalidAnswer) {
			t.Error(err)
		}
		length = []byte{0, 0, 0, 1}
		if _, err := d.JSONDocument(ctx, ""); !errors.Is(err, client.ErrLimit) {
			t.Error(err)
		}
		if len(sent) != 0 {
			t.Errorf("%q", sent)
		}
	})
}

// A request is refused by the number of its texts before anything is made of them.
func TestJSONKeepsNothingForZeros(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		called := 0
		if err := b.ServeJSON(server.JSONService{Request: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			called++
			return json.RawMessage("1"), nil
		}}); err != nil {
			t.Fatal(err)
		}
		d, ctx := dial(t, b), t.Context()
		const size = 1 << 20
		allocated := func(data []byte, want error) uint64 {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, err := d.ReadWrite(ctx, adscodec.GroupJSON, 0, 16, data)
			runtime.ReadMemStats(&after)
			if !errors.Is(err, want) {
				t.Error(err)
			}
			return after.TotalAlloc - before.TotalAlloc
		}
		text := append(bytes.Repeat([]byte{' '}, size-1), 0)
		control := allocated(text, adscodec.CodeInvalidData) // no JSON
		if zeros := allocated(make([]byte, size), adscodec.CodeInvalidData); zeros > control+2*size {
			t.Errorf("%d bytes allocated for a megabyte of zeros, and %d for one of text", zeros, control)
		}
		if called != 0 {
			t.Error("the function was called")
		}
	})
}
