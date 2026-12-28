// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// The application says which task a symbol belongs to, and a client subscribes in its context.
func TestContext(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		works(t, "types", b.AddTypes(adscodec.DataType{Name: "ST_Task", DataType: 65, Size: 4, Members: []adscodec.DataType{
			{Name: "a", Type: "INT", DataType: 2, Size: 2}, {Name: "b", Type: "INT", DataType: 2, Offset: 2, Size: 2}}}))
		const flags = 3<<8 | adscodec.SymbolFlagStatic | adscodec.SymbolFlagInitOnReset
		works(t, "symbols", b.AddSymbol(server.Symbol{Name: "Task.whole", Type: "ST_Task", Writable: true, Flags: flags}))
		works(t, "a part", b.AddSymbol(server.Symbol{Name: "Task.whole.b", Type: "INT", Writable: true}))
		works(t, "from a description", b.AddSymbols([]adscodec.Symbol{{Name: "Task.next", Type: "INT", Size: 2, Flags: 5<<8 | adscodec.SymbolFlagReference}}, true))
		if err := b.AddSymbol(server.Symbol{Name: "Task.no", Type: "INT", Flags: adscodec.SymbolFlagReference}); !errors.Is(err, server.ErrSymbol) {
			t.Errorf("a flag of the type: %v", err)
		}
		works(t, "more types", b.AddTypes(adscodec.DataType{Name: "ST_More", DataType: 65, Size: 1}))

		d := dial(t, b)
		for name, want := range map[string]uint32{"Task.whole": flags, "Task.whole.b": flags, "Task.whole.a": flags, "Task.next": 5 << 8, "Main.rw": 0} {
			if got, err := d.Symbol(t.Context(), name); err != nil || got.Flags != want {
				t.Errorf("%s: flags %#x, want %#x, %v", name, got.Flags, want, err)
			}
		}

		symbol := func(name string) client.SubscribeRequest {
			got, err := d.Symbol(t.Context(), name)
			works(t, name, err)
			return client.SubscribeRequest{Group: got.Group, Offset: got.Offset, Length: int(got.Size), Cycle: 10 * time.Millisecond}
		}
		subscribe := func(r client.SubscribeRequest, mode adscodec.TransMode) (int, error) {
			n := 0
			r.Mode = mode
			sub, err := d.Subscribe(t.Context(), r, func(client.Sample) { n++ })
			if err != nil {
				return 0, err
			}
			time.Sleep(105 * time.Millisecond)
			err = sub.Unsubscribe(t.Context())
			return n, err
		}
		inContext := adscodec.TransCyclicContext
		for _, v := range []struct {
			name   string
			mode   adscodec.TransMode
			cyclic bool
		}{
			{"Task.whole", adscodec.TransCyclicInContext, true}, {"Task.whole", adscodec.TransOnChangeInContext, false}, {"Task.whole", inContext + 3, true},
			{"Task.whole.b", inContext + 3, true}, {"Task.next", inContext + 5, true}, {"Main.rw", inContext, true},
		} {
			if n, err := subscribe(symbol(v.name), v.mode); err != nil || v.cyclic != (n > 5) || n == 0 {
				t.Errorf("%s, mode %d: %d samples, %v", v.name, v.mode, n, err)
			}
		}
		for name, mode := range map[string]adscodec.TransMode{"Task.whole": inContext, "Task.whole.b": inContext + 5, "Task.next": inContext + 3, "Main.rw": inContext + 1, "Main.ro": inContext + 16} {
			_, err := subscribe(symbol(name), mode)
			code(t, name, err, adscodec.CodeTransModeNotSupported)
		}
		// The process image has no symbol that says a task.
		works(t, "an area", b.AddArea(adscodec.GroupInput, 4, false))
		input, err := adscodec.ParseAddress("%IB0")
		works(t, "an address", err)
		for mode, ok := range map[adscodec.TransMode]bool{inContext: true, inContext + 3: false} {
			if _, err := subscribe(client.SubscribeRequest{Group: input.Group, Offset: input.Offset, Length: 1, Cycle: 10 * time.Millisecond}, mode); (err == nil) != ok {
				t.Errorf("an input, mode %d: %v", mode, err)
			}
		}
	})
}

func TestServeSystemState(t *testing.T) {
	system(t, []uint16{10000}, func(t *testing.T, on map[uint16]*server.Server, c *client.Client, _ *routed) {
		want := adscodec.SystemState{DeviceState: adscodec.DeviceState{ADS: adscodec.StateRun}, RestartIndex: 7, Version: 3, Revision: 1, Build: 4026, Flags: adscodec.SystemRedundant}
		var failure error
		works(t, "serve", on[10000].ServeSystemState(func(context.Context) (adscodec.SystemState, error) { return want, failure }))
		system := c.SystemService(plc.NetID)
		got, err := system.State(t.Context())
		gives(t, "the state", got, err, want)
		failure = adscodec.CodeBusy
		_, err = system.State(t.Context())
		code(t, "refused", err, adscodec.CodeBusy)
		_, err = system.Device().Read(t.Context(), adscodec.GroupSystemState, 1, adscodec.SystemStateLen)
		code(t, "another offset", err, adscodec.CodeInvalidIndexOffset)
		works(t, "take away", on[10000].ServeSystemState(nil))
		_, err = system.State(t.Context())
		code(t, "no service", err, adscodec.CodeInvalidIndexGroup)
	})
}
