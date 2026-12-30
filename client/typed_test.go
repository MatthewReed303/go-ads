// SPDX-License-Identifier: MIT

package client

import (
	"errors"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
)

type twoInts struct {
	A int16 `ads:"a,type=INT"`
	B int16 `ads:"b,type=INT"`
}

func TestSymbol(t *testing.T) {
	opened(t, nil, func(t *testing.T, p *program, cl *Client, h *Variable[any]) {
		defer func() { _ = h.Close(t.Context()) }()
		types, ctx := h.Types(), t.Context()
		x := NewSymbol[twoInts]("x", "STRUCT")
		if v, err := x.Read(ctx, types); err != nil || v != (twoInts{1, 2}) || x.Name() != "x" {
			t.Error(v, err)
		}
		if err := x.Write(ctx, types, twoInts{5, 6}); err != nil || len(p.written) != 1 || string(p.written[0]) != "\x05\x00\x06\x00" {
			t.Errorf("wrote %x, %v", p.written, err)
		}
		v, err := x.Open(ctx, types)
		if err != nil {
			t.Fatal(err)
		}
		if err := v.Close(ctx); err != nil {
			t.Error(err)
		}
		r := x.ReadOnly()
		if v, err := r.Read(ctx, types); err != nil || v.B != 2 && v.B != 6 || r.Name() != "x" {
			t.Error(v, err)
		}
		ro, err := NewReadOnlySymbol[twoInts]("x", "").Open(ctx, types)
		if err != nil {
			t.Fatal(err)
		}
		var a, b twoInts
		if a, err = ro.Read(ctx); err != nil {
			t.Error(err)
		}
		if err := ro.ReadInto(ctx, &b); err != nil || a != b || ro.Symbol().Name != "x" || ro.Types() != types || ro.Check(ctx) != nil {
			t.Error(a, b, err)
		}
		b = twoInts{}
		if err := ReadAll(ctx, ro.Into(&b)); err != nil && !errors.Is(err, adscodec.CodeServiceNotSupported) {
			t.Error(err)
		}
		_, err = ro.Subscribe(ctx, SubscribeRequest{}, nil)
		want(t, err, ErrNotSent)
		if err := ro.Close(ctx); err != nil {
			t.Error(err)
		}

		// Another type is found before a value is read or written, and leaves no handle.
		written, open := len(p.written), p.open
		bad := NewSymbol[any]("x", "UNION")
		_, err = bad.Read(ctx, types)
		want(t, err, ErrNotSent, adscodec.ErrMapping)
		if !strings.Contains(err.Error(), `"x"`) {
			t.Error(err)
		}
		want(t, bad.Write(ctx, types, 1), ErrNotSent, adscodec.ErrMapping)
		_, err = bad.Open(ctx, types)
		want(t, err, ErrNotSent, adscodec.ErrMapping)
		_, err = bad.ReadOnly().Open(ctx, types)
		want(t, err, ErrNotSent, adscodec.ErrMapping)
		if len(p.written) != written || p.open != open {
			t.Errorf("%d writes and %d handles more", len(p.written)-written, p.open-open)
		}
	})
}
