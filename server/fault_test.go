// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// always makes one fault happen to each request in its scope.
func always(f server.Fault) func(server.FaultRequest) (server.Fault, bool) {
	return func(r server.FaultRequest) (server.Fault, bool) { return f, r.In(f.Scope) }
}

func chosen(t *testing.T, s *server.Server, names ...string) *server.Selection {
	t.Helper()
	sel, err := s.Select(names...)
	if err != nil {
		t.Fatal(err)
	}
	return sel
}

func TestFaults(t *testing.T) {
	timeout := client.WithRequestTimeout(5 * time.Second)
	lost := func(err error) bool { return errors.Is(err, client.ErrOutcomeUnknown) }
	for name, x := range map[string]struct {
		fault  server.Fault
		err    func(error) bool // of the write
		after  time.Duration
		effect bool
		ends   bool // the connection
	}{
		"refused":      {server.Fault{Kind: server.FaultRefuse, Code: adscodec.CodeNotReady}, func(err error) bool { return errors.Is(err, adscodec.CodeNotReady) }, 0, false, false},
		"delayed":      {server.Fault{Kind: server.FaultDelay, Delay: 3 * time.Second}, func(err error) bool { return err == nil }, 3 * time.Second, true, false},
		"too late":     {server.Fault{Kind: server.FaultDelay, Delay: 7 * time.Second}, lost, 5 * time.Second, true, false},
		"silent":       {server.Fault{Kind: server.FaultSilence}, lost, 5 * time.Second, false, false},
		"answer lost":  {server.Fault{Kind: server.FaultLoseAnswer}, lost, 5 * time.Second, true, false},
		"disconnected": {server.Fault{Kind: server.FaultDisconnect}, lost, 0, false, true},
		"cut":          {server.Fault{Kind: server.FaultCutAnswer}, lost, 0, true, true},
		"unknown":      {server.Fault{Kind: 99}, func(err error) bool { return err == nil }, 0, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			run(t, nil, func(t *testing.T, b *bench) {
				d, ctx := dial(t, b, timeout), t.Context()
				h, err := d.Open(ctx, "Main.rw")
				must(t, err)
				other, err := d.Open(ctx, "Main.rw2")
				must(t, err)
				x.fault.Symbols = chosen(t, b.Server, "Main.rw")
				b.SetFaults(always(x.fault))
				start := time.Now()
				if err := h.Write(ctx, []byte{7, 0}); !x.err(err) {
					t.Errorf("%v", err)
				}
				if took := time.Since(start); took != x.after {
					t.Errorf("after %v, want %v", took, x.after)
				}
				if v, _ := b.Value("Main.rw"); (v[0] == 7) != x.effect {
					t.Errorf("the value is % x", v)
				}
				_, err = other.Read(ctx)
				if (err != nil) != x.ends {
					t.Error("another symbol:", err)
				}
				b.SetFaults(nil)
				if x.ends {
					d = dial(t, b, timeout)
				}
				if _, err := client.Read[int64](ctx, d, "Main.rw"); err != nil {
					t.Error(err)
				}
				time.Sleep(5 * time.Second) // the late answer is for nobody
				synctest.Wait()
				if s := b.Stats(); s.Memory != 0 || s.Handlers != 0 {
					t.Errorf("%+v", s)
				}
			})
		})
	}
}

// A fault is for the requests in its scope, whatever way they name the symbol.
func TestFaultScope(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		plant(t, b)
		must(t, b.AddTypes(adscodec.DataType{Name: "FB", DataType: 65, Size: 2, Flags: adscodec.TypeFlagMethods, Members: []adscodec.DataType{intMember("x", 0)}, Methods: []adscodec.Method{{Name: "Go"}, {Name: "Stop"}}},
			adscodec.DataType{Name: adscodec.VariantType, DataType: 65, Size: 24}),
			b.AddSymbol(server.Symbol{Name: "Main.fb", Type: "FB"}), b.AddSymbol(server.Symbol{Name: "Main.fb2", Type: "FB"}), b.AddSymbol(server.Symbol{Name: "Main.v", Type: adscodec.VariantType}),
			b.HandleSymbol("Main.prop", "INT", func(context.Context, server.Request) ([]byte, error) { return []byte{1, 0}, nil }, nil),
			b.AddArea(adscodec.GroupInput, 2, true))
		for _, m := range [][2]string{{"Main.fb", "Go"}, {"Main.fb", "Stop"}, {"Main.fb2", "Go"}} {
			must(t, b.HandleMethod(m[0], m[1], func(context.Context, server.Call) (server.Result, error) { return server.Result{}, nil }))
		}
		d, ctx := dial(t, b), t.Context()
		where := func(name string) uint32 { return placeOf(t, b, name) }
		handles := map[string]uint32{}
		for _, name := range []string{"P.a", "P.a.speed", "P.a.name", "P.b", "Main.prop", "Main.v$", "Main.fb#Go", "Main.fb#Stop", "Main.fb2#Go"} {
			handles[name] = numberOf(t, d, name)
		}
		read := func(group, offset uint32, n int) func() error {
			return func() error { _, err := d.Read(ctx, group, offset, n); return err }
		}
		both := func(group, offset uint32, n int, data string) func() error {
			return func() error { _, err := d.ReadWrite(ctx, group, offset, n, []byte(data)); return err }
		}
		byHandle := func(name string, n int) func() error {
			return read(adscodec.GroupValueByHandle, handles[name], n)
		}
		call := func(name string) func() error { return both(adscodec.GroupValueByHandle, handles[name], 0, "") }
		requests := map[string]func() error{
			"state":      func() error { _, err := d.State(ctx); return err },
			"speed":      read(adscodec.GroupMemory, where("P.a.speed"), 4),
			"a":          byHandle("P.a", 16),
			"a.speed":    byHandle("P.a.speed", 4),
			"a.name":     byHandle("P.a.name", 8),
			"b":          byHandle("P.b", 16),
			"b by name":  both(adscodec.GroupValueByName, 0, 16, "p.B\x00"),
			"b info":     both(adscodec.GroupInfoByName, 0, 12, "P.b\x00"),
			"no name":    both(adscodec.GroupHandleByName, 0, 4, "\xff\x00"),
			"prop":       byHandle("Main.prop", 2),
			"variant":    byHandle("Main.v$", 2),
			"go":         call("Main.fb#Go"),
			"stop":       call("Main.fb#Stop"),
			"go2":        call("Main.fb2#Go"),
			"a write":    func() error { return d.Write(ctx, adscodec.GroupValueByHandle, handles["P.b"], make([]byte, 16)) },
			"an input":   read(adscodec.GroupInput, 0x1F400, 2),
			"beyond":     read(adscodec.GroupMemory, 1<<30, 2),
			"an unknown": read(adscodec.GroupValueByHandle, 0xFFFF, 2),
			"another":    read(0x1234, 0, 2),
			"subscription": func() error {
				s, err := d.Subscribe(ctx, client.SubscribeRequest{Group: adscodec.GroupMemory, Offset: where("P.fixed"), Length: 2}, func(client.Sample) {})
				if err == nil {
					err = s.Unsubscribe(ctx)
				}
				return err
			},
			"a long name": both(adscodec.GroupHandleByName, 0, 4, strings.Repeat("x", 5000)+"\x00"),
			"go by name":  both(adscodec.GroupHandleByName, 0, 4, "MAIN.fb#go\x00"),
			"malformed":   both(adscodec.GroupSumRead, 1<<20, 4, "x"),
		}
		for what, x := range map[string]struct {
			scope server.Scope
			want  []string
		}{
			"a member":      {server.Scope{Symbols: chosen(t, b.Server, "P.a.speed")}, []string{"a", "a.speed", "speed"}},
			"a whole":       {server.Scope{Symbols: chosen(t, b.Server, "P.a.speed", "P.a", "P.a.name")}, []string{"a", "a.name", "a.speed", "speed"}},
			"a pattern":     {server.Scope{Symbols: chosen(t, b.Server, "p.*.NAME")}, []string{"a", "a write", "a.name", "b", "b by name", "b info"}},
			"others":        {server.Scope{Symbols: chosen(t, b.Server, "Main.prop", "Main.v")}, []string{"prop", "variant"}},
			"a pattern too": {server.Scope{Symbols: chosen(t, b.Server, "Main.v*")}, []string{"variant"}},
			"an instance":   {server.Scope{Symbols: chosen(t, b.Server, "Main.fb")}, []string{"go", "go by name", "stop"}},
			"a method":      {server.Scope{Symbols: chosen(t, b.Server, "main.fb#go")}, []string{"go", "go by name"}},
			"adjacent":      {server.Scope{Symbols: chosen(t, b.Server, "P.fixed")}, []string{"subscription"}},
			"methods":       {server.Scope{Operations: []server.Operation{server.OperationMethod}}, []string{"go", "go2", "stop"}},
			"writes to b":   {server.Scope{Symbols: chosen(t, b.Server, "P.b"), Operations: []server.Operation{server.OperationWrite}}, []string{"a write"}},
			"other client":  {server.Scope{Source: ams.Addr{Port: 1}}, nil},
			"none selected": {server.Scope{Symbols: chosen(t, b.Server)}, nil},
		} {
			b.SetFaults(always(server.Fault{Scope: x.scope, Kind: server.FaultRefuse, Code: adscodec.CodeNotReady}))
			var got []string
			for name, do := range requests {
				if err := do(); errors.Is(err, adscodec.CodeNotReady) {
					got = append(got, name)
				}
			}
			if slices.Sort(got); !slices.Equal(got, x.want) {
				t.Errorf("%s: %v, want %v", what, got, x.want)
			}
		}
		// Without a scope it is every request, also one that cannot be read.
		b.SetFaults(always(server.Fault{Kind: server.FaultRefuse, Code: adscodec.CodeNotReady}))
		for name, do := range requests {
			code(t, name, do(), adscodec.CodeNotReady)
		}
		must(t, b.AddTypes(adscodec.DataType{Name: "ARRAY [0..100000] OF BYTE", Type: "BYTE", DataType: 17, Size: 100_001, Dimensions: []adscodec.Dimension{{Length: 100_001}}}),
			b.AddSymbol(server.Symbol{Name: "Main.many", Type: "ARRAY [0..100000] OF BYTE"}))
		for _, names := range [][]string{{"P.none"}, {"P.a", "Q.*"}, {"P.a#Go"}, {"Main.many[*]"}} {
			if _, err := b.Select(names...); !errors.Is(err, server.ErrSymbol) {
				t.Errorf("%v: %v", names, err)
			}
		}
	})
}

// Of a sum, a refusal is for its items in the scope, and any other fault for all of it.
func TestFaultsOfSums(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		d, ctx := dial(t, b, client.WithRequestTimeout(time.Second)), t.Context()
		at := func(name string) uint32 { return placeOf(t, b, name) }
		refuse := server.Fault{Scope: server.Scope{Symbols: chosen(t, b.Server, "Main.rw")}, Kind: server.FaultRefuse, Code: adscodec.CodeNotReady}
		b.SetFaults(always(refuse))
		reads := []adscodec.ReadRequest{{Group: adscodec.GroupMemory, Offset: at("Main.ro"), Length: 2}, {Group: adscodec.GroupMemory, Offset: at("Main.rw"), Length: 2}}
		for name, read := range map[string]func(context.Context, []adscodec.ReadRequest) ([]adscodec.SumResult, error){"read": d.SumRead, "ex": d.SumReadEx, "ex2": d.SumReadEx2} {
			if r, err := read(ctx, reads); err != nil || r[0].Code != 0 || r[0].Data[0] != 1 || r[1].Code != adscodec.CodeNotReady {
				t.Errorf("%s: %+v, %v", name, r, err)
			}
		}
		writes := []adscodec.WriteRequest{{Group: adscodec.GroupMemory, Offset: at("Main.rw"), Data: []byte{1, 0}}, {Group: adscodec.GroupMemory, Offset: at("Main.rw2"), Data: []byte{2, 0, 0, 0}}}
		if r, err := d.SumWrite(ctx, writes); err != nil || r[0].Code != adscodec.CodeNotReady || r[1].Code != 0 {
			t.Errorf("%+v, %v", r, err)
		}
		both := []adscodec.ReadWriteRequest{{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("Main.rw\x00")}, {Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("Main.ro\x00")}}
		if r, err := d.SumReadWrite(ctx, both); err != nil || r[0].Code != adscodec.CodeNotReady || r[1].Code != 0 {
			t.Errorf("%+v, %v", r, err)
		}
		items := []client.SubscribeItem{}
		for _, name := range []string{"Main.rw", "Main.ro"} {
			items = append(items, client.SubscribeItem{SubscribeRequest: client.SubscribeRequest{Group: adscodec.GroupMemory, Offset: at(name), Length: 2}, Handler: func(client.Sample) {}})
		}
		subs, err := d.SumSubscribe(ctx, items)
		if err != nil || !errors.Is(subs[0].Err, adscodec.CodeNotReady) || subs[1].Err != nil {
			t.Errorf("%+v, %v", subs, err)
		}
		// The form without return codes cannot say which item it was.
		_, err = d.ReadWrite(ctx, adscodec.GroupSumRead, 0, 4, sumReadBody(reads))
		code(t, "a sum without codes", err, adscodec.CodeNotReady)

		b.SetFaults(always(server.Fault{Scope: refuse.Scope, Kind: server.FaultLoseAnswer}))
		if _, err := d.SumWrite(ctx, writes); !errors.Is(err, client.ErrOutcomeUnknown) {
			t.Error(err)
		}
		if v, _ := b.Value("Main.rw"); v[0] != 1 {
			t.Errorf("% x", v)
		}
		b.SetFaults(always(server.Fault{Kind: server.FaultRefuse, Code: adscodec.CodeNotReady, Scope: server.Scope{Operations: []server.Operation{server.OperationSubscribe}}}))
		if r, err := d.SumUnsubscribe(ctx, []*client.Subscription{subs[1].Subscription}); err != nil || r[0].Code != adscodec.CodeNotReady {
			t.Errorf("%+v, %v", r, err)
		}
		// The end of a subscription is about no symbol.
		b.SetFaults(always(server.Fault{Kind: server.FaultSilence, Scope: server.Scope{Symbols: chosen(t, b.Server, "Main.*")}}))
		s, err := d.Subscribe(ctx, client.SubscribeRequest{Group: adscodec.GroupSymbolVersion, Length: 1}, func(client.Sample) {})
		must(t, err)
		if r, err := d.SumUnsubscribe(ctx, []*client.Subscription{s}); err != nil || r[0].Code != 0 {
			t.Errorf("%+v, %v", r, err)
		}
	})
}

func sumReadBody(items []adscodec.ReadRequest) (b []byte) {
	for _, i := range items {
		b = append(b, i.Append(nil)...)
	}
	return b
}

// A subscription whose answer was lost runs at the device, as on a PLC.
func TestFaultOfSubscription(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		d, ctx := dial(t, b, client.WithRequestTimeout(time.Second)), t.Context()
		b.SetFaults(always(server.Fault{Kind: server.FaultLoseAnswer}))
		if _, err := d.Subscribe(ctx, client.SubscribeRequest{Group: adscodec.GroupMemory, Length: 2}, func(client.Sample) {}); !errors.Is(err, client.ErrOutcomeUnknown) {
			t.Error(err)
		}
		b.SetFaults(nil)
		time.Sleep(time.Second)
		if s := b.Stats(); s.Notifications == 0 {
			t.Errorf("%+v", s)
		}
		// Samples that are held come late, with the value of then.
		var got []byte
		s, err := d.Subscribe(ctx, client.SubscribeRequest{Group: adscodec.GroupMemory, Offset: placeOf(t, b, "Main.rw"), Length: 2, Cycle: 10 * time.Millisecond}, func(s client.Sample) { got = append(got, s.Data[0]) })
		must(t, err)
		time.Sleep(time.Second)
		b.HoldSamples(func() bool { return true })
		for i := range byte(3) {
			must(t, b.SetValue("Main.rw", []byte{i + 1, 0}))
			time.Sleep(time.Second)
		}
		b.HoldSamples(nil)
		time.Sleep(time.Second)
		must(t, s.Unsubscribe(ctx))
		if !slices.Equal(got, []byte{0, 3}) {
			t.Error(got)
		}
	})
}

// The answers that wait have a limit, and none is left behind: not by a client that ends,
// by a handler that does not answer any more, nor by the server.
func TestDelayedAnswers(t *testing.T) {
	run(t, []server.Option{server.WithLimits(server.Limits{Handlers: 4})}, func(t *testing.T, b *bench) {
		release := make(chan struct{})
		must(t, b.HandleRead(0x1234, func(context.Context, server.Request) ([]byte, error) { <-release; return nil, nil }))
		all := server.Fault{Kind: server.FaultDelay, Delay: time.Hour}
		b.SetFaults(always(all))
		connect := func() rawProgram {
			conn, err := b.ln.Dialer("192.0.2.20:7")(t.Context(), "", "")
			must(t, err)
			return play(t, conn)
		}
		c := connect()
		read := func(id uint32, group uint32) {
			c.send(ams.Header{Target: plc, Source: source, Command: adscodec.CmdRead, StateFlags: adscodec.FlagCommand, InvokeID: id}, adscodec.ReadRequest{Group: group, Offset: 0, Length: 2}.Append(nil))
		}
		for round := range 2 {
			for id := range uint32(server.MaxDelayed) {
				read(id, adscodec.GroupMemory)
			}
			read(1, adscodec.GroupMemory) // the same ID as one that waits, over the limit
			if f := c.next(); f.InvokeID != 1 || codeOf(t, f) != adscodec.CodeBusy {
				t.Errorf("%+v", f)
			}
			_ = c.Close()
			synctest.Wait()
			if s := b.Stats(); s.Memory != 0 || s.Connections != 0 {
				t.Errorf("round %d: %+v", round, s)
			}
			c = connect()
		}
		read(1, 0x1234) // its handler runs when the client ends
		read(1, 0x1234) // and a second one with its ID is not delayed
		synctest.Wait()
		_ = c.Close()
		synctest.Wait()
		close(release)
		synctest.Wait()
		c = connect()
		for id := range uint32(server.MaxDelayed) {
			read(id, adscodec.GroupMemory)
		}
		synctest.Wait()
		if s := b.Stats(); s.Memory == 0 {
			t.Error("a place is still taken")
		}
		// Shutdown waits for answers, and gives them up with its context.
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := b.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Error(err)
		}
	})
}

// What has no answer, such as a line for the log, is refused or lost, and nothing else.
func TestFaultWithoutAnswer(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		conn, err := b.ln.Dialer("192.0.2.20:7")(t.Context(), "", "")
		must(t, err)
		c := play(t, conn)
		must(t, b.ServeLog(server.LogService{Receive: func(context.Context, server.LogLine) {}}))
		faults := 0
		for kind := server.FaultRefuse; kind <= server.FaultCutAnswer; kind++ {
			if kind == server.FaultDisconnect {
				continue
			}
			b.SetFaults(func(r server.FaultRequest) (server.Fault, bool) {
				faults++
				return server.Fault{Kind: kind, Code: adscodec.CodeNotReady, Delay: time.Hour}, true
			})
			c.send(ams.Header{Target: plc, Source: source, Command: adscodec.CmdNotification, InvokeID: 5}, logLine())
			c.silent(kind.String())
		}
		b.SetFaults(nil)
		c.send(ams.Header{Target: plc, Source: source, Command: adscodec.CmdReadState, InvokeID: 5}, nil)
		if f := c.next(); codeOf(t, f) != 0 || faults != 5 {
			t.Errorf("%+v after %d faults", f, faults)
		}
		if s := server.FaultKind(9).String(); s != "FaultKind(9)" {
			t.Error(s)
		}
	})
}
