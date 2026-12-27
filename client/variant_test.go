// SPDX-License-Identifier: MIT

package client

import (
	"errors"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
)

// Whichever request fails, there is an error, no handle is left, and a write is sent once
// at most.
func TestVariantFails(t *testing.T) {
	value := adscodec.Variant{Type: "STRING(5)", Value: "hello"}
	table, err := adscodec.NewTypes(nil, adscodec.TypeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := table.EncodeVariant(value)
	if err != nil {
		t.Fatal(err)
	}
	changed := func(p *program) {
		p.types = typeTable(t, adscodec.DataType{Name: adscodec.VariantType, DataType: 65, Size: 24})
		p.entry = adscodec.Symbol{Name: "x", Type: adscodec.VariantType, Size: 24}
		p.vars["x$"] = stream
	}
	reads, writes := 0, 0
	for n := range 40 {
		for _, writing := range []bool{false, true} {
			run(t, nil, func(t *testing.T, cl *Client, d *device) {
				p := newProgram(t)
				changed(p)
				go p.run(t, d, nil)
				dev, ctx := cl.Device(plcAddr), t.Context()
				types, err := dev.Types(ctx)
				if err != nil {
					t.Fatal(err)
				}
				at, failed := p.asked+n, false
				p.fail = func(request int) bool { failed = failed || request == at; return request == at }
				if writing {
					err = WriteVariant(ctx, types, "x", value)
				} else {
					var got adscodec.Variant
					if got, err = ReadVariant(ctx, types, "x"); err == nil && got != value {
						t.Errorf("%+v", got)
					}
				}
				if len(p.written) > 1 || cl.Stats().Handles != 0 {
					t.Errorf("request %d: %d written, %d handles", n, len(p.written), cl.Stats().Handles)
				}
				switch {
				case err != nil && writing:
					writes++
					if errors.Is(err, ErrNotSent) && len(p.written) > 0 {
						t.Errorf("request %d: %v, but it was sent", n, err)
					}
				case err != nil:
					reads++
				case !failed && len(p.written) == 0 && writing:
					t.Errorf("request %d: nothing written", n)
				}
			})
		}
	}
	if reads < 10 || writes < 10 {
		t.Errorf("%d reads and %d writes failed", reads, writes)
	}
}

func TestVariantAnswers(t *testing.T) {
	huge := make([]byte, variantLength+100)
	huge[16], huge[19], huge[22] = 1, 1, 30 // 16 MiB and one byte
	for name, c := range map[string]struct {
		stream []byte
		want   error
	}{"nonsense": {[]byte{1, 2, 3}, adscodec.ErrMalformed}, "too large": {huge, ErrLimit}} {
		run(t, nil, func(t *testing.T, cl *Client, d *device) {
			p := newProgram(t)
			p.types = typeTable(t, adscodec.DataType{Name: adscodec.VariantType, DataType: 65, Size: 24})
			p.entry = adscodec.Symbol{Name: "x", Type: adscodec.VariantType, Size: 24}
			p.vars["x$"] = c.stream
			go p.run(t, d, nil)
			if v, err := ReadVariant(t.Context(), cl.Device(plcAddr), "x"); !errors.Is(err, c.want) || v.Type != "" {
				t.Errorf("%s: %+v, %v", name, v, err)
			}
		})
	}
}

// A table without the types of the program does not say how a text is encoded.
func TestVariantEncoding(t *testing.T) {
	run(t, nil, func(t *testing.T, cl *Client, d *device) {
		p := newProgram(t)
		p.entry = adscodec.Symbol{Name: "x", Type: adscodec.VariantType, Size: 24}
		go p.run(t, d, nil)
		types, err := cl.Device(plcAddr).ElementaryTypes(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		p.busy = true
		_, err = ReadVariant(t.Context(), types, "x")
		want(t, err, ErrNotSent, adscodec.CodeBusy)
	})
}
