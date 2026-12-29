// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/transport"
	"github.com/otfabric/go-ads/server"
)

func TestNC(t *testing.T) {
	system(t, []uint16{adscodec.PortNC}, func(t *testing.T, on map[uint16]*server.Server, c *client.Client, _ *routed) {
		var calls []string
		ctx, s, nc := t.Context(), on[adscodec.PortNC], c.NC(plc.NetID)
		x := adscodec.AxisInfo{ID: 1, Name: []byte("X axis with a name of 30 bytes"), Type: adscodec.AxisContinuous, Cycle: 2 * time.Millisecond, Unit: []byte("mm")}
		z := adscodec.AxisInfo{ID: 255, Name: []byte("Z")}
		state := adscodec.AxisState{Error: 1, Position: 2, PositionModulo: 3, SetPosition: 4, SetPositionModulo: 5, Velocity: 6, SetVelocity: 7, Lag: 8,
			Acceleration: 9, SetAcceleration: 10, SetJerk: 11, SetTorque: 12, Coupling: 13}
		status := adscodec.AxisStatus{Ready: true, Referenced: true, MovingUp: true, Busy: true, Motion: adscodec.MotionAccelerating, Monitoring: adscodec.MonitorPositionLag}
		works(t, "serve", s.ServeNC(server.NCService{SAF: 2 * time.Millisecond, SVB: 10 * time.Millisecond, Axes: []server.NCAxis{
			{Info: x, State: state, Status: status, Reset: does(&calls, "reset"), Stop: does(&calls, "stop")},
			{Info: z}, {Info: adscodec.AxisInfo{ID: 0x20}}, {Info: adscodec.AxisInfo{ID: 0x25}}, // these have the groups of %M
		}}))
		saf, svb, err := nc.CycleTimes(ctx)
		gives(t, "cycle times", []time.Duration{saf, svb}, err, []time.Duration{2 * time.Millisecond, 10 * time.Millisecond})
		ids, err := nc.Axes(ctx)
		gives(t, "axes", ids, err, []uint32{1, 255, 0x20, 0x25})
		info, err := nc.Axis(1).Info(ctx)
		gives(t, "info", info, err, x)
		info, err = nc.Axis(255).Info(ctx)
		z.Unit = []byte{}
		gives(t, "the other one", info, err, z)
		got, err := nc.Axis(1).State(ctx)
		gives(t, "state", got, err, state)
		is, err := nc.Axis(1).Status(ctx)
		gives(t, "status", is, err, status)
		works(t, "reset", nc.Axis(1).Reset(ctx))
		works(t, "stop", nc.Axis(1).Stop(ctx))
		if !slices.Equal(calls, []string{"reset", "stop"}) {
			t.Error(calls)
		}

		// The values that have an offset too, as documented.
		d := at(c, adscodec.PortNC)
		for offset, want := range map[uint32]float64{0x10002: 2, 0x10003: 3, 0xA: 4, 0xB: 5, 0x10005: 6, 0xE: 7, 0x2000F: 8, 0x10006: 9, 0xF: 10, 0x10: 11, 0x11: 12} {
			b, err := d.Read(ctx, 0x4101, offset, 8)
			gives(t, "value", b, err, binary.LittleEndian.AppendUint64(nil, math.Float64bits(want)))
		}
		for offset, want := range map[uint32]byte{1: 1, 0x20: 13} {
			b, err := d.Read(ctx, 0x4101, offset, 4)
			gives(t, "number", b, err, []byte{want, 0, 0, 0})
		}

		// A subscription, in which the axis moves.
		samples := make(chan client.AxisSample, 9)
		sub, err := nc.Axis(1).WatchState(ctx, 100*time.Millisecond, func(a client.AxisSample) { samples <- a })
		if err != nil {
			t.Fatal(err)
		}
		if a := <-samples; a.Err != nil || a.State != state {
			t.Errorf("%+v", a)
		}
		state.Position, status.AtTarget = 99, true
		works(t, "move", s.SetAxis(1, state, status))
		if err := s.SetAxis(2, state, status); err == nil {
			t.Error("an axis that is not there moved")
		}
		if a := <-samples; a.State != state {
			t.Errorf("%+v", a)
		}
		is, err = nc.Axis(1).Status(ctx)
		gives(t, "status", is, err, status)
		for _, id := range []uint32{0x20, 0x25} {
			info, err := nc.Axis(id).Info(ctx)
			gives(t, "an ID that is an area", info.ID, err, id)
		}
		works(t, "unsubscribe", sub.Unsubscribe(ctx))

		for name, err := range map[string]error{
			"what the other axis has not": nc.Axis(255).Stop(ctx),
			"an axis that is not there":   second2(nc.Axis(2).State(ctx)),
		} {
			code(t, name, err, adscodec.CodeInvalidIndexGroup)
		}
		code(t, "less than it has", second2(d.Read(ctx, 0x4101, 0, 128)), adscodec.CodeInvalidSize)
		code(t, "a stop with data", d.Write(ctx, 0x4201, 2, []byte{0}), adscodec.CodeInvalidSize)
		code(t, "a value that is not there", second2(d.Read(ctx, 0x4101, 0x999, 8)), adscodec.CodeInvalidIndexOffset)
		code(t, "a movement", d.Write(ctx, 0x4201, 0x20, make([]byte, 24)), adscodec.CodeInvalidIndexOffset)

		for name, n := range map[string]server.NCService{
			"a part of a step":    {SAF: 50},
			"a negative time":     {SVB: -100},
			"a time of an axis":   {Axes: []server.NCAxis{{Info: adscodec.AxisInfo{ID: 1, Cycle: 1}}}},
			"no ID":               {Axes: []server.NCAxis{{}}},
			"a large ID":          {Axes: []server.NCAxis{{Info: adscodec.AxisInfo{ID: 256}}}},
			"the same axis twice": {Axes: []server.NCAxis{{Info: x}, {Info: x}}},
			"a long name":         {Axes: []server.NCAxis{{Info: adscodec.AxisInfo{ID: 1, Name: make([]byte, 31)}}}},
			"a long unit":         {Axes: []server.NCAxis{{Info: adscodec.AxisInfo{ID: 1, Unit: make([]byte, 11)}}}},
		} {
			if err := s.ServeNC(n); !errors.Is(err, adscodec.ErrValue) {
				t.Errorf("%s: %v", name, err)
			}
		}
		ids, err = nc.Axes(ctx)
		gives(t, "after refusals", ids, err, []uint32{1, 255, 0x20, 0x25})
		works(t, "an area", s.AddArea(adscodec.GroupRetain, 8, false))
		if err := s.ServeNC(server.NCService{Axes: []server.NCAxis{{Info: adscodec.AxisInfo{ID: 0x30}}}}); !errors.Is(err, adscodec.ErrValue) {
			t.Error("an axis at the place of an area:", err)
		}
		if err := s.AddArea(adscodec.GroupData, 8, false); err != nil {
			t.Error(err)
		}
		works(t, "take it away", s.ServeNC(server.NCService{}))
		code(t, "an NC that is gone", second2(nc.Axes(ctx)), adscodec.CodeInvalidIndexGroup)
		if _, err := d.Read(ctx, adscodec.GroupMemory, 0, 1); err != nil {
			t.Error("%M is there again:", err)
		}
	})
}

func TestJSONService(t *testing.T) {
	system(t, []uint16{851}, func(t *testing.T, on map[uint16]*server.Server, c *client.Client, _ *routed) {
		var calls []string
		ctx, d, s := t.Context(), at(c, 851), on[851]
		document := json.RawMessage(`{"a":1}`)
		works(t, "serve", s.ServeJSON(server.JSONService{
			Request: func(_ context.Context, r json.RawMessage) (json.RawMessage, error) {
				switch string(r) {
				case `"wrong"`:
					return json.RawMessage("{"), nil
				case `"refused"`:
					return nil, adscodec.CodeSymbolNotFound
				}
				return json.RawMessage(`{"asked":` + string(r) + `}`), nil
			},
			Document: func(_ context.Context, path string) (json.RawMessage, error) {
				if path == "nope" {
					return nil, adscodec.CodeNotFound
				}
				return document, nil
			},
			SetDocument: func(_ context.Context, path, member string, v json.RawMessage) error {
				calls = append(calls, path+"|"+member+"|"+string(v))
				return nil
			},
			DeleteDocument: func(_ context.Context, path, member string) error {
				calls = append(calls, path+"|"+member)
				return nil
			},
		}))
		v, err := d.JSON(ctx, map[string]string{"symbol": "MAIN.n"})
		gives(t, "request", string(v), err, `{"asked":{"symbol":"MAIN.n"}}`)
		code(t, "a refusal", second2(d.JSON(ctx, "refused")), adscodec.CodeSymbolNotFound)
		code(t, "an answer that is no JSON", second2(d.JSON(ctx, "wrong")), adscodec.CodeDeviceError)
		v, err = d.JSONDocument(ctx, "")
		gives(t, "document", string(v), err, string(document))
		works(t, "set", d.SetJSONDocument(ctx, "p", "m", 5))
		works(t, "delete", d.DeleteJSONDocument(ctx, "p", ""))
		works(t, "clear", d.ClearJSONDocument(ctx))
		if !reflect.DeepEqual(calls, []string{"p|m|5", "p|", "|"}) {
			t.Errorf("%q", calls)
		}
		text := []byte("{}\x00")
		for name, err := range map[string]error{
			"no zero":         second2(d.ReadWrite(ctx, adscodec.GroupJSON, 0, 99, []byte("{}"))),
			"two texts":       second2(d.ReadWrite(ctx, adscodec.GroupJSON, 0, 99, []byte("{}\x00{}\x00"))),
			"no JSON":         second2(d.ReadWrite(ctx, adscodec.GroupJSON, 0, 99, []byte("{\x00"))),
			"a write":         d.Write(ctx, adscodec.GroupJSON, 0, text),
			"set without one": d.Write(ctx, adscodec.GroupJSONSet, 0, []byte("\x00\x00")),
			"set no JSON":     d.Write(ctx, adscodec.GroupJSONSet, 0, []byte("\x00\x00{\x00")),
		} {
			code(t, name, err, adscodec.CodeInvalidData)
		}
		code(t, "another offset", second2(d.ReadWrite(ctx, adscodec.GroupJSON, 1, 99, text)), adscodec.CodeInvalidIndexOffset)
		code(t, "another offset of the length", second2(d.Read(ctx, adscodec.GroupJSONLength, 1, 4)), adscodec.CodeInvalidIndexOffset)
		code(t, "no room", second2(d.ReadWrite(ctx, adscodec.GroupJSON, 0, 5, text)), adscodec.CodeInvalidSize)
		code(t, "a path that is not there", second2(d.ReadWrite(ctx, adscodec.GroupJSONGet, 0, 99, []byte("nope\x00"))), adscodec.CodeNotFound)
		works(t, "another service", s.ServeJSON(server.JSONService{Document: func(context.Context, string) (json.RawMessage, error) { return nil, adscodec.CodeNotReady }}))
		code(t, "a document that is not ready", second2(d.JSONDocument(ctx, "")), adscodec.CodeNotReady)
		code(t, "what the new one has not", second2(d.JSON(ctx, 1)), adscodec.CodeInvalidIndexGroup)
		works(t, "take it away", s.ServeJSON(server.JSONService{}))
	})
}

// A program gets the note of TwinCAT when the router closes, also a client and a server of
// this module.
func TestRouterSaysThatItStops(t *testing.T) {
	withLocal(t, nil, func(t *testing.T, r localRouter) {
		p := play(t, r.conn(t))
		if p.port(0) == (ams.Addr{}) {
			t.Fatal("no port")
		}
		c := r.register(t, 0)
		reg := r.serve(t, device(t, helper, 1))
		start := time.Now()
		_ = r.Close()
		if d := time.Since(start); d != 0 {
			t.Error("Close took", d)
		}
		if f, ok := <-p.frames; !ok || f.kind != transport.KindRouterNote || !bytes.Equal(f.data, make([]byte, 4)) {
			t.Errorf("%+v, %v", f, ok)
		}
		if f, ok := <-p.frames; ok {
			t.Errorf("%+v after the end", f)
		}
		<-c.Done()
		if err := c.Err(); !errors.Is(err, client.ErrRouterStopped) {
			t.Error(err)
		}
		<-reg.Done()
		if err := reg.Err(); !errors.Is(err, server.ErrRouterStopped) {
			t.Error(err)
		}
		synctest.Wait()
	})
}

// One that does not read holds up the end for a second.
func TestRouterStopsWithoutReader(t *testing.T) {
	withLocal(t, nil, func(t *testing.T, r localRouter) {
		c := r.conn(t)
		synctest.Wait()
		start := time.Now()
		_ = r.Close()
		if d := time.Since(start); d != transport.GiveBack {
			t.Error("Close took", d)
		}
		_ = c.Close()
	})
}

// A subscription to a value that the application takes away, or serves shorter, ends with
// a sample without data. The device goes on.
func TestSubscriptionEndsWithItsValue(t *testing.T) {
	x := server.NCService{Axes: []server.NCAxis{{Info: adscodec.AxisInfo{ID: 1, Name: []byte("X")}}}}
	y := server.NCService{Axes: []server.NCAxis{{Info: adscodec.AxisInfo{ID: 2, Name: []byte("Y")}}}}
	state := adscodec.GroupNCAxisState + 1
	for name, c := range map[string]struct {
		first, next server.NCService
		publish     int // bytes of a value of the application at the address, when the NC is not there
		ends        bool
	}{
		"the NC is taken away":               {x, server.NCService{}, 0, true},
		"another axis":                       {x, y, 0, true},
		"the same axis again":                {x, x, 0, false},
		"a shorter value of the application": {x, y, 4, true},
		"a value of the application":         {x, y, 8, false},
	} {
		for _, mode := range []adscodec.TransMode{adscodec.TransCyclic, adscodec.TransOnChange} {
			t.Run(fmt.Sprint(name, ", mode ", mode), func(t *testing.T) {
				system(t, []uint16{adscodec.PortNC}, func(t *testing.T, on map[uint16]*server.Server, cl *client.Client, r *routed) {
					s := on[adscodec.PortNC]
					works(t, "serve", s.ServeNC(c.first))
					samples := make(chan client.Sample, 999)
					_, err := at(cl, adscodec.PortNC).Subscribe(t.Context(), client.SubscribeRequest{Group: state, Offset: 0x0A, Length: 8, Mode: mode, Cycle: 50 * time.Millisecond},
						func(v client.Sample) { samples <- v })
					works(t, "subscribe", err)
					if v := <-samples; len(v.Data) != 8 {
						t.Fatalf("the first sample has % X", v.Data)
					}
					works(t, "serve again", s.ServeNC(c.next))
					if c.publish > 0 {
						works(t, "publish", s.Publish(state, 0x0A, make([]byte, c.publish)))
					}
					time.Sleep(time.Second)
					synctest.Wait()
					ended := false
					for len(samples) > 0 {
						if v := <-samples; len(v.Data) == 0 {
							ended = true
						} else if ended {
							t.Error("a sample after the end")
						}
					}
					if left := r.Clients(); ended != c.ends || len(left) != 1 || (left[0].Subscriptions == 0) != c.ends {
						t.Errorf("ended: %t, and the client has %+v", ended, left)
					}
					if _, err := at(cl, adscodec.PortNC).State(t.Context()); err != nil {
						t.Error("the device afterwards:", err)
					}
				})
			})
		}
	}
}

// A service does not take an index group that has published values: clients may be
// subscribed to them, and an address cannot be taken away.
func TestServiceOverPublishedValues(t *testing.T) {
	system(t, []uint16{adscodec.PortNC}, func(t *testing.T, on map[uint16]*server.Server, cl *client.Client, _ *routed) {
		s := on[adscodec.PortNC]
		group := adscodec.GroupNCAxisState + 1
		works(t, "publish", s.Publish(group, 1, make([]byte, 64)))
		samples := make(chan client.Sample, 999)
		_, err := at(cl, adscodec.PortNC).Subscribe(t.Context(), client.SubscribeRequest{Group: group, Offset: 1, Length: 64, Mode: adscodec.TransCyclic, Cycle: 50 * time.Millisecond},
			func(v client.Sample) { samples <- v })
		works(t, "subscribe", err)
		x := server.NCService{Axes: []server.NCAxis{{Info: adscodec.AxisInfo{ID: 1, Name: []byte("X")}}}}
		if err := s.ServeNC(x); err == nil || !strings.Contains(err.Error(), "published") {
			t.Error("an axis over a published value:", err)
		}
		works(t, "another axis", s.ServeNC(server.NCService{Axes: []server.NCAxis{{Info: adscodec.AxisInfo{ID: 2, Name: []byte("Y")}}}}))
		if err := s.Publish(adscodec.GroupNCAxisState+2, 1, make([]byte, 4)); err == nil {
			t.Error("a value in an index group of the NC was published")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		for len(samples) > 0 {
			if v := <-samples; len(v.Data) != 64 {
				t.Fatalf("a sample of %d bytes", len(v.Data))
			}
		}
	})
}
