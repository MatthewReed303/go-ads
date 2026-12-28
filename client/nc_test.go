// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"encoding/binary"
	"reflect"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

func TestNCRequests(t *testing.T) {
	id := ams.NetID{5, 1, 2, 3, 1, 1}
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		n, ctx := c.NC(id), t.Context()
		state := adscodec.AxisState{Position: 12.5, Lag: -0.25}
		serviceCall{500, adscodec.CmdRead, readRequest(0x4107, 0, 256), state.Append(nil), state, asAny(n.Axis(7).State), false}.check(t, d)
		serviceCall{500, adscodec.CmdRead, readRequest(0x1100, 3, 4), make([]byte, 4), []uint32(nil), asAny(n.Axes), false}.check(t, d)
		if n.Axis(7).ID() != 7 {
			t.Error("another ID")
		}
		word := func(v ...uint32) (b []byte) {
			for _, v := range v {
				b = binary.LittleEndian.AppendUint32(b, v)
			}
			return b
		}
		four := func(v ...uint32) []byte { return counted(word(v...)...) }
		var got [][]byte
		answers := func(all ...[]byte) chan struct{} {
			done := make(chan struct{})
			got = nil
			go func() {
				defer close(done)
				for _, a := range all {
					h, data := d.next()
					got = append(got, data)
					d.send(answerTo(h), a)
				}
			}()
			return done
		}

		done := answers(four(2), four(1, 9))
		ids, err := n.Axes(ctx)
		<-done
		if err != nil || !reflect.DeepEqual(ids, []uint32{1, 9}) || !bytes.Equal(got[1], readRequest(0x1100, 0x33, 8)) {
			t.Errorf("%v, %v, % x", ids, err, got)
		}
		for name, wrong := range map[string][][]byte{
			"too many":    {four(256)},
			"a short one": {four(2), four(1)},
			"an ID of 0":  {four(1), four(0)},
			"a large ID":  {four(1), four(256)},
		} {
			done := answers(wrong...)
			ids, err := n.Axes(ctx)
			<-done
			if ids != nil {
				t.Errorf("%s: %v", name, ids)
			}
			want(t, err, ErrInvalidAnswer, adscodec.ErrMalformed)
		}

		done = answers(four(20000), four(100000))
		saf, svb, err := n.CycleTimes(ctx)
		<-done
		if err != nil || saf != 2*time.Millisecond || svb != 10*time.Millisecond || !bytes.Equal(got[0], readRequest(0x1000, 0x10, 4)) || !bytes.Equal(got[1], readRequest(0x1000, 0x12, 4)) {
			t.Errorf("%v, %v, %v, % x", saf, svb, err, got)
		}
		done = answers(four(20000), refusal)
		_, _, err = n.CycleTimes(ctx)
		<-done
		want(t, err, adscodec.CodeInvalidIndexGroup)

		// A write without data. When a router says that nobody answered, nobody knows.
		for offset, f := range map[uint32]func(context.Context) error{1: n.Axis(255).Reset, 2: n.Axis(255).Stop} {
			done := answers(ok())
			err := f(ctx)
			<-done
			if err != nil || !bytes.Equal(got[0], word(0x42FF, offset, 0)) {
				t.Errorf("%v, % x", err, got[0])
			}
			done = answers(word(uint32(adscodec.CodeDeviceTimeout)))
			err = f(ctx)
			<-done
			want(t, err, ErrOutcomeUnknown, adscodec.CodeDeviceTimeout)
		}

		for _, id := range []uint32{0, 256} {
			a := n.Axis(id)
			_, err := a.State(ctx)
			want(t, err, ErrNotSent, adscodec.ErrValue)
			_, err = a.Info(ctx)
			want(t, err, ErrNotSent, adscodec.ErrValue)
			_, err = a.Status(ctx)
			want(t, err, ErrNotSent, adscodec.ErrValue)
			_, err = a.WatchState(ctx, 0, func(AxisSample) {})
			want(t, err, ErrNotSent, adscodec.ErrValue)
			want(t, a.Stop(ctx), ErrNotSent, adscodec.ErrValue)
		}
		if _, err := n.Axis(1).WatchState(ctx, 0, nil); err == nil {
			t.Error("without a handler")
		}

		// A part of the wrong length, and one that the device refuses.
		single, _ := adscodec.AppendCounted(ok(), append(word(0, 1), 0))
		for _, a := range [][]byte{single, refusal} {
			done := answers(a)
			_, err := n.Axis(1).Status(ctx)
			<-done
			if err == nil {
				t.Error("no error")
			}
		}
	})
	run(t, single(100), func(t *testing.T, c *Client, d *device) {
		a := c.NC(id).Axis(1)
		_ = d.answers(t, counted(1, 0, 0, 0), refusal, counted(), counted(), counted())
		_, err := a.Info(t.Context())
		want(t, err, adscodec.CodeInvalidIndexGroup)
		_ = d.answers(t, counted(1), counted(), counted(), counted(), counted())
		_, err = a.Info(t.Context())
		want(t, err, ErrInvalidAnswer, adscodec.ErrMalformed)
	})
}

// One sample that is too short is reported, and the next ones still come.
func TestWatchState(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		state := adscodec.AxisState{Position: 1}
		go func() {
			h, b := d.next()
			// Cyclic, 256 bytes, every 10 ms.
			if h.Target.Port != 500 || !bytes.Equal(b[:24], []byte{1, 0x41, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 3, 0, 0, 0, 0, 0, 0, 0, 0xA0, 0x86, 1, 0}) {
				t.Errorf("%+v % x", h, b)
			}
			d.send(answerTo(h), append(ok(), 7, 0, 0, 0))
			samples, _ := adscodec.AppendNotification(nil, []adscodec.Sample{{Handle: 7, Data: []byte{1}}, {Handle: 7, Data: state.Append(nil)}})
			d.send(ams.Header{Target: c.LocalAddr(), Source: h.Target, Command: adscodec.CmdNotification, StateFlags: adscodec.FlagCommand}, samples)
		}()
		got := make(chan AxisSample, 2)
		if _, err := c.NC(systemID).Axis(1).WatchState(t.Context(), 10*time.Millisecond, func(s AxisSample) { got <- s }); err != nil {
			t.Fatal(err)
		}
		want(t, (<-got).Err, ErrInvalidAnswer, adscodec.ErrMalformed)
		if s := <-got; s.Err != nil || s.State != state {
			t.Errorf("%+v", s)
		}
	})
}
