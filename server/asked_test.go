// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/transport"
	"github.com/otfabric/go-ads/server"
)

// way is one way of a request to a function of the application.
type way struct {
	command uint16
	body    []byte
	is      uint16 // the command that the function sees
	changes bool   // it has an event of a change
}

// ways returns the requests that reach a function for an index group, alone and in each sum,
// and those for a symbol by its name and by handle, for a method by handle and for the state.
func ways(group, symbol, method uint32) map[string]way {
	const read, write, both = adscodec.CmdRead, adscodec.CmdWrite, adscodec.CmdReadWrite
	data := []byte{1, 0}
	name := []byte("Main.app\x00")
	size := uint32(len(name))
	join := func(b []byte, more ...byte) []byte { return append(b, more...) }
	return map[string]way{
		"read":                       {read, words(group, 0, 2), read, false},
		"write":                      {write, join(words(group, 0, 2), data...), write, true},
		"read and write":             {both, join(words(group, 0, 2, 2), data...), both, true},
		"sum of reads":               {both, words(adscodec.GroupSumRead, 1, 6, 12, group, 0, 2), read, false},
		"sum of reads with lengths":  {both, words(adscodec.GroupSumReadEx, 1, 10, 12, group, 0, 2), read, false},
		"sum of reads, short":        {both, words(adscodec.GroupSumReadEx2, 1, 10, 12, group, 0, 2), read, false},
		"sum of writes":              {both, join(words(adscodec.GroupSumWrite, 1, 4, 14, group, 0, 2), data...), write, true},
		"sum of both":                {both, join(words(adscodec.GroupSumReadWrite, 1, 10, 18, group, 0, 2, 2), data...), both, true},
		"symbol by name":             {both, join(words(adscodec.GroupValueByName, 0, 2, size), name...), both, false},
		"symbol by name in a sum":    {both, join(words(adscodec.GroupSumReadWrite, 1, 10, 16+size, adscodec.GroupValueByName, 0, 2, size), name...), both, false},
		"symbol by handle":           {read, words(adscodec.GroupValueByHandle, symbol, 2), read, false},
		"symbol by handle, write":    {write, join(words(adscodec.GroupValueByHandle, symbol, 2), data...), write, true},
		"symbol by handle in a sum":  {both, words(adscodec.GroupSumRead, 1, 6, 12, adscodec.GroupValueByHandle, symbol, 2), read, false},
		"symbol by handle, sum, set": {both, join(words(adscodec.GroupSumWrite, 1, 4, 14, adscodec.GroupValueByHandle, symbol, 2), data...), write, true},
		"method":                     {both, words(adscodec.GroupValueByHandle, method, 0, 0), both, true},
		"state":                      {adscodec.CmdWriteControl, words(uint32(adscodec.StateStop), 0), adscodec.CmdWriteControl, true},
		"line of the log":            {adscodec.CmdNotification, logLine(), adscodec.CmdNotification, false},
	}
}

func logLine() []byte {
	b, _ := adscodec.LogLine{Text: "a", Sender: "b"}.Append(nil)
	return b
}

// asks gives a server a function for each of ways, and returns the requests that reach them
// on the connection of r.
func asks(t *testing.T, b *bench, r raw, group uint32, fn func(ctx context.Context, r server.Request)) map[string]way {
	t.Helper()
	h := func(ctx context.Context, r server.Request) ([]byte, error) { fn(ctx, r); return make([]byte, 2), nil }
	b.HandleControl(h)
	must(t, b.HandleRead(group, h), b.HandleChange(group, h), b.HandleSymbol("Main.app", "INT", h, h),
		b.AddTypes(adscodec.DataType{Name: "FB_Pump", Size: 2, Members: []adscodec.DataType{{Name: "a", Type: "INT", Size: 2}}, Methods: []adscodec.Method{{Name: "Stop"}}}),
		b.AddSymbol(server.Symbol{Name: "Main.pump", Type: "FB_Pump"}),
		b.HandleMethod("Main.pump", "Stop", func(ctx context.Context, c server.Call) (server.Result, error) {
			fn(ctx, c.Request)
			return server.Result{}, nil
		}),
		b.ServeLog(server.LogService{Receive: func(ctx context.Context, l server.LogLine) {
			fn(ctx, server.Request{ConnID: l.ConnID, Remote: l.Remote, Source: l.Source, Identity: server.IdentityClaimed, Command: adscodec.CmdNotification})
		}}))
	open := func(name string) uint32 {
		b := r.exchange(way{command: adscodec.CmdReadWrite, body: append(words(adscodec.GroupHandleByName, 0, 4, uint32(len(name)+1)), name+"\x00"...)})
		if len(b) != 12 {
			t.Fatalf("no handle for %s: %x", name, b)
		}
		return binary.LittleEndian.Uint32(b[8:])
	}
	return ways(group, open("Main.app"), open("Main.pump#Stop"))
}

// exchange sends a request of ways on the connection and returns the body of the answer.
// A line of the log has none.
func (r raw) exchange(w way) []byte {
	r.t.Helper()
	must(r.t, r.send(w.command, 4, w.body))
	if w.command == adscodec.CmdNotification {
		synctest.Wait()
		return nil
	}
	_, err := r.Next()
	must(r.t, err)
	body, err := r.Body()
	must(r.t, err)
	synctest.Wait()
	return body
}

// changes returns the events of changes, and forgets all events.
func (b *bench) changes() []server.Event {
	out := append(b.of(server.ChangeDone), b.of(server.ChangeRefused)...)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = nil
	return out
}

// Whatever way a request comes, the function of the application knows who asks, and so does
// who gets the event of a change.
func TestRequestTellsWhoAsks(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		var seen []server.Request
		r := rawDial(t, b)
		for name, w := range asks(t, b, r, 0x4040, func(_ context.Context, r server.Request) { seen = append(seen, r) }) {
			seen = nil
			b.changes()
			body := r.exchange(w)
			if len(seen) != 1 {
				t.Errorf("%s: %d calls, answer %x", name, len(seen), body)
				continue
			}
			if q := seen[0]; q.ConnID != 1 || q.Remote.Addr() != clientIP || q.Source != source || q.Identity != server.IdentityClaimed || q.Command != w.is {
				t.Errorf("%s: %+v", name, q)
			}
			changes := b.changes()
			if len(changes) > 0 != w.changes {
				t.Errorf("%s: %d events of a change", name, len(changes))
			}
			for _, e := range changes {
				if e.ConnID != 1 || e.Remote.Addr() != clientIP || e.Source != source || e.Identity != server.IdentityClaimed || e.Target != plc || e.InvokeID != 5 || e.Command != w.is {
					t.Errorf("%s: %+v", name, e)
				}
			}
		}
	})
}

// The events of a router about a client or a program have who that is, too.
func TestRouterEventsTellWho(t *testing.T) {
	withLocal(t, nil, func(t *testing.T, r localRouter) {
		p := play(t, r.conn(t))
		if a := p.port(900); a.Port != 900 {
			t.Fatal(a)
		}
		_ = p.port(plc.Port) // that of the device: refused
		p.control(transport.KindPortClose, transport.Port(900)...)
		_ = p.Close()
		synctest.Wait()
		r.mu.Lock()
		defer r.mu.Unlock()
		seen := map[server.EventKind]int{}
		for _, e := range r.events {
			if seen[e.Kind]++; e.Identity != server.IdentityLocal || e.ConnID != 1 {
				t.Errorf("%+v", e)
			}
		}
		if seen[server.ProgramRegistered] != 1 || seen[server.ProgramRefused] != 1 || seen[server.ClientEnded] != 1 {
			t.Errorf("%v", seen)
		}
	})
	atDeviceWith(t, nil, server.Forwarding{Rules: []server.ForwardRule{rule(server.Observe)}}, nil, func(t *testing.T, g gateway, _ *server.Server) {
		c := g.dial(t, source)
		defer shut(t, c)
		code(t, "a write", c.Device(far).Write(t.Context(), server.SymbolGroup, 0, []byte{1, 0}), adscodec.CodeAccessDenied)
		refused := 0
		for _, e := range g.all() {
			if e.Kind == server.ForwardRefused {
				if refused++; e.Identity != server.IdentityClaimed || e.ConnID != 1 || e.Source != source {
					t.Errorf("%+v", e)
				}
			}
		}
		if refused != 1 {
			t.Errorf("%d refused", refused)
		}
	})
}

// fails is how a function of the application does not return.
var fails = map[string]func(){"panics": func() { panic("the application") }, "ends its goroutine": runtime.Goexit}

// A function of the application that panics, or ends its goroutine, is counted once and
// logged, whatever way the request came. Its client gets an error, and the next request is
// served.
func TestFunctionThatDoesNotReturn(t *testing.T) {
	for how, fail := range fails {
		var log logged
		run(t, []server.Option{server.WithLogger(log.logger()), server.WithLimits(server.Limits{Handlers: 1})}, func(t *testing.T, b *bench) {
			r := rawDial(t, b)
			panics := uint64(0)
			for name, w := range asks(t, b, r, 0x4040, func(context.Context, server.Request) { fail() }) {
				b.changes()
				time.Sleep(time.Second) // each kind of record comes once in it
				body := r.exchange(w)
				if panics++; b.Stats().Panics != panics || b.Stats().Handlers != 0 {
					t.Errorf("%s that %s: %+v", name, how, b.Stats())
					panics = b.Stats().Panics
				}
				// A sum of requests that can change something has an event when it fails as a
				// whole, as it does with the end of its goroutine.
				whole := how == "ends its goroutine" && name == "symbol by name in a sum"
				if changes := b.changes(); len(changes) > 0 != (w.changes || whole) {
					t.Errorf("%s that %s: %d events of a change", name, how, len(changes))
				}
				failed := false
				for i := 0; i+4 <= len(body); i++ { // of the request, or of the item
					failed = failed || adscodec.ReturnCode(binary.LittleEndian.Uint32(body[i:])) == adscodec.CodeDeviceError
				}
				if !failed && w.command != adscodec.CmdNotification {
					t.Errorf("%s that %s: answer %x", name, how, body)
				}
			}
			records, text := log.records(t)
			told := 0
			for _, v := range records {
				if v["msg"] == "ads server: callback panicked" && v["callback"] == "handler" {
					told++
				}
			}
			if told != int(panics) {
				t.Errorf("%s: %d records for %d: %s", how, told, panics, text)
			}
			open := int64(len("Main.pump") + 256) // the handle of the method
			if st := b.Stats(); st.Memory != open || st.Faults != 0 || st.Connections != 1 {
				t.Errorf("%s: left %+v", how, st)
			}
		})
	}
}

// The same for the functions of the services: they run as handlers do, alone and in a sum.
func TestServiceThatDoesNotReturn(t *testing.T) {
	route, err := adscodec.RouteEntry{Name: "x", NetID: ams.NetID{10, 0, 0, 66, 1, 1}, Address: "10.0.0.66", Transport: 1}.Append(nil)
	must(t, err)
	command := func(typ adscodec.EtherCATCommandType) []byte {
		return adscodec.EtherCATCommand{Type: typ}.Append(nil)
	}
	type request struct {
		read, both    bool
		group, offset uint32
		data          []byte
	}
	for how, fail := range fails {
		run(t, nil, func(t *testing.T, b *bench) {
			e := func(context.Context) error { fail(); return nil }
			must(t, b.ServeRoutes(server.RouteService{
				List:   func(context.Context) ([]adscodec.RouteEntry, error) { fail(); return nil, nil },
				Add:    func(context.Context, adscodec.RouteEntry) error { fail(); return nil },
				Remove: func(context.Context, string) error { fail(); return nil },
				Switch: func(context.Context, string, adscodec.RouteSwitch) error { fail(); return nil },
			}), b.ServeEtherCAT(server.EtherCATService{
				State:  func(context.Context) (adscodec.EtherCATState, error) { fail(); return 0, nil },
				Slaves: func(context.Context) ([]server.EtherCATSlave, error) { fail(); return nil, nil },
				Frames: func(context.Context) (adscodec.FrameCounters, error) { fail(); return adscodec.FrameCounters{}, nil },
				Clocks: func(context.Context) (adscodec.ClockStatistics, error) {
					fail()
					return adscodec.ClockStatistics{}, nil
				},
				Command: func(_ context.Context, c adscodec.EtherCATCommand) (adscodec.EtherCATCommand, error) {
					fail()
					return c, nil
				},
				ChangeCommand: func(_ context.Context, c adscodec.EtherCATCommand) (adscodec.EtherCATCommand, error) {
					fail()
					return c, nil
				},
				SetState:      func(context.Context, adscodec.EtherCATState) error { fail(); return nil },
				SetSlaveState: func(context.Context, uint16, adscodec.EtherCATState) error { fail(); return nil },
				ResetFrames:   e, StartClocks: e, StopClocks: e, ClearClocks: e,
			}), b.ServeNC(server.NCService{SAF: 2 * time.Millisecond, SVB: 10 * time.Millisecond, Axes: []server.NCAxis{
				{Info: adscodec.AxisInfo{ID: 1, Name: []byte("X"), Unit: []byte("mm"), Cycle: 2 * time.Millisecond}, Reset: e, Stop: e},
			}}), b.ServeJSON(server.JSONService{
				Request:        func(context.Context, json.RawMessage) (json.RawMessage, error) { fail(); return nil, nil },
				Document:       func(context.Context, string) (json.RawMessage, error) { fail(); return nil, nil },
				SetDocument:    func(context.Context, string, string, json.RawMessage) error { fail(); return nil },
				DeleteDocument: func(context.Context, string, string) error { fail(); return nil },
			}))
			r := rawDial(t, b)
			panics := uint64(0)
			check := func(what string, w way) {
				t.Helper()
				r.exchange(w)
				if panics++; b.Stats().Panics != panics || b.Stats().Handlers != 0 || b.Stats().Memory != 0 {
					t.Errorf("%s that %s: %+v", what, how, b.Stats())
					panics = b.Stats().Panics
				}
			}
			for what, q := range map[string]request{
				"routes, list":            {read: true, group: adscodec.GroupListRoutes},
				"routes, add":             {group: adscodec.GroupAddRoute, data: route},
				"routes, remove":          {group: adscodec.GroupRemoveRoute, data: []byte("x\x00")},
				"routes, switch":          {group: adscodec.GroupSwitchRoute, offset: uint32(adscodec.RouteDisable), data: []byte("x\x00")},
				"EtherCAT, state":         {read: true, group: adscodec.GroupEtherCATState, offset: adscodec.OffsetEtherCATMasterState},
				"EtherCAT, slaves":        {read: true, group: adscodec.GroupEtherCATSlaveCount},
				"EtherCAT, addresses":     {read: true, group: adscodec.GroupEtherCATAddresses},
				"EtherCAT, frames":        {read: true, group: adscodec.GroupEtherCATFrames},
				"EtherCAT, clocks":        {read: true, group: adscodec.GroupEtherCATClocks},
				"EtherCAT, set state":     {group: adscodec.GroupEtherCATState, offset: uint32(adscodec.EtherCATOp)},
				"EtherCAT, slave state":   {group: adscodec.GroupEtherCATSlaveStates, offset: 1001, data: []byte{byte(adscodec.EtherCATOp), 0}},
				"EtherCAT, reset frames":  {group: adscodec.GroupEtherCATFrames},
				"EtherCAT, clocks start":  {group: adscodec.GroupEtherCATClocks, offset: adscodec.OffsetClocksStart},
				"EtherCAT, clocks stop":   {group: adscodec.GroupEtherCATClocks, offset: adscodec.OffsetClocksStop},
				"EtherCAT, clocks clear":  {group: adscodec.GroupEtherCATClocks, offset: adscodec.OffsetClocksClear},
				"EtherCAT, a read":        {both: true, group: adscodec.GroupEtherCATCommand, data: command(adscodec.EtherCATBRD)},
				"EtherCAT, a write":       {both: true, group: adscodec.GroupEtherCATCommand, data: command(adscodec.EtherCATBWR)},
				"NC, reset":               {group: adscodec.GroupNCAxisFunction + 1, offset: adscodec.OffsetAxisReset},
				"NC, stop":                {group: adscodec.GroupNCAxisFunction + 1, offset: adscodec.OffsetAxisStop},
				"JSON, request":           {both: true, group: adscodec.GroupJSON, data: []byte("{}\x00")},
				"JSON, length":            {read: true, group: adscodec.GroupJSONLength},
				"JSON, document":          {both: true, group: adscodec.GroupJSONGet, data: []byte("\x00")},
				"JSON, set document":      {group: adscodec.GroupJSONSet, data: []byte("\x00a\x001\x00")},
				"JSON, delete a document": {group: adscodec.GroupJSONDelete, data: []byte("\x00a\x00")},
			} {
				size := uint32(len(q.data))
				const room = 2048
				switch {
				case q.read:
					check(what, way{command: adscodec.CmdRead, body: words(q.group, q.offset, room)})
					check(what+" in a sum", way{command: adscodec.CmdReadWrite, body: words(adscodec.GroupSumRead, 1, 4+room, 12, q.group, q.offset, room)})
				case q.both:
					check(what, way{command: adscodec.CmdReadWrite, body: append(words(q.group, q.offset, room, size), q.data...)})
					check(what+" in a sum", way{command: adscodec.CmdReadWrite, body: append(words(adscodec.GroupSumReadWrite, 1, 8+room, 16+size, q.group, q.offset, room, size), q.data...)})
				default:
					check(what, way{command: adscodec.CmdWrite, body: append(words(q.group, q.offset, size), q.data...)})
					check(what+" in a sum", way{command: adscodec.CmdReadWrite, body: append(words(adscodec.GroupSumWrite, 1, 4, 12+size, q.group, q.offset, size), q.data...)})
				}
			}
			if st := b.Stats(); st.Faults != 0 || st.Connections != 1 {
				t.Errorf("%s: left %+v", how, st)
			}
		})
	}
}
