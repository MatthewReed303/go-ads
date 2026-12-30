// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
)

func intMember(name string, at uint32) adscodec.DataType {
	return adscodec.DataType{Name: name, Type: "INT", DataType: 2, Offset: at, Size: 2}
}

func symbolOf(name, typ string, size, flags uint32) adscodec.Symbol {
	return adscodec.Symbol{Name: name, Type: typ, Size: size, Flags: flags}
}

// before and after are two programs. The types with "Same" in their name stay, and every
// address moves.
func before() server.Program {
	return server.Program{Writable: true, Types: []adscodec.DataType{
		{Name: "ST_Same", DataType: 65, Size: 4, Comment: "one", Members: []adscodec.DataType{intMember("a", 0), intMember("b", 2)}},
		{Name: "ST_Other", DataType: 65, Size: 4, Members: []adscodec.DataType{intMember("a", 0), intMember("b", 2)}},
		{Name: "ST_Holds", DataType: 65, Size: 4, Members: []adscodec.DataType{{Name: "o", Type: "ST_Other", DataType: 65, Size: 4}}},
		{Name: "E_Mode", Type: "INT", DataType: 2, Size: 2, Enum: []adscodec.EnumValue{{Name: "Off", Value: 0}, {Name: "On", Value: 1}}},
		{Name: "ST_Bits", DataType: 65, Size: 1, Members: []adscodec.DataType{{Name: "x", Type: "BIT", DataType: 33, Size: 1, Offset: 3, Flags: adscodec.TypeFlagBitValues}}},
		{Name: "FB_Pump", DataType: 65, Size: 2, Flags: adscodec.TypeFlagMethods, Members: []adscodec.DataType{intMember("speed", 0)}, Methods: []adscodec.Method{
			{Name: "Stays", Parameters: []adscodec.Parameter{{Name: "x", Type: "INT", DataType: 2, Size: 2, Flags: adscodec.ParameterFlagIn}}},
			{Name: "Changes", Parameters: []adscodec.Parameter{{Name: "x", Type: "INT", DataType: 2, Size: 2, Flags: adscodec.ParameterFlagIn}}},
			{Name: "Takes", Parameters: []adscodec.Parameter{{Name: "x", Type: "ST_Other", DataType: 65, Size: 4, Flags: adscodec.ParameterFlagIn}}},
			{Name: "Goes"}}},
		{Name: adscodec.VariantType, DataType: 65, Size: 24},
		{Name: "ST_Any", DataType: 65, Size: 24, Members: []adscodec.DataType{{Name: "v", Type: adscodec.VariantType, DataType: 65, Size: 24}}},
	}, Symbols: []adscodec.Symbol{
		symbolOf("M.same", "ST_Same", 4, 0), symbolOf("M.kept", "INT", 2, adscodec.SymbolFlagPersistent), symbolOf("M.keptOther", "ST_Other", 4, adscodec.SymbolFlagPersistent),
		symbolOf("M.other", "ST_Other", 4, 0), symbolOf("M.other.a", "INT", 2, 0), symbolOf("M.holds", "ST_Holds", 4, 0), symbolOf("M.mode", "E_Mode", 2, 0), symbolOf("M.wide", "INT", 2, 0), symbolOf("M.gone", "INT", 2, 0),
		symbolOf("M.bits", "ST_Bits", 1, 0), symbolOf("M.bits.x", "BIT", 1, 0), symbolOf("M.p", "POINTER TO INT", 8, 0), symbolOf("M.lost", "POINTER TO INT", 8, 0),
		symbolOf("M.pump", "FB_Pump", 2, 0), symbolOf("M.v", adscodec.VariantType, 24, 0), symbolOf("M.vgone", adscodec.VariantType, 24, 0), symbolOf("M.any", "ST_Any", 24, 0),
	}, Values: []server.Value{{Name: "M.same", Data: []byte{1, 0, 2, 0}}, {Name: "M.kept", Data: []byte{3, 0}}}}
}

func after() server.Program {
	p := before()
	p.Types[0].Comment = "two"
	p.Types[1].Members = []adscodec.DataType{intMember("b", 0), intMember("a", 2)}
	p.Types[3].Enum = []adscodec.EnumValue{{Name: "Off", Value: 0}, {Name: "Auto", Value: 1}}
	fb := &p.Types[5]
	fb.Methods = slices.Clone(fb.Methods[:3])
	fb.Methods[1].Parameters = []adscodec.Parameter{{Name: "x", Type: "DINT", DataType: 3, Size: 4, Flags: adscodec.ParameterFlagIn}}
	p.Symbols = append([]adscodec.Symbol{symbolOf("M.first", "BYTE", 1, 0), symbolOf("M.new", "ARRAY [0..2] OF INT", 6, 0)}, p.Symbols...)
	p.Types = append(p.Types, adscodec.DataType{Name: "ARRAY [0..2] OF INT", Type: "INT", DataType: 2, Size: 6, Dimensions: []adscodec.Dimension{{Length: 3}}})
	p.Symbols = slices.DeleteFunc(p.Symbols, func(s adscodec.Symbol) bool { return s.Name == "M.gone" || s.Name == "M.vgone" })
	for i := range p.Symbols {
		if p.Symbols[i].Name == "M.wide" {
			p.Symbols[i] = symbolOf("M.wide", "DINT", 4, 0)
		}
	}
	p.Values = []server.Value{{Name: "M.same", Data: []byte{11, 0, 12, 0}}, {Name: "M.kept", Data: []byte{13, 0}}, {Name: "M.keptOther", Data: []byte{14, 0, 15, 0}}, {Name: "M.other", Data: []byte{16, 0, 17, 0}},
		{Name: "M.mode", Data: []byte{1, 0}}, {Name: "M.wide", Data: []byte{18, 0, 0, 0}}}
	p.Set = []server.Value{{Name: "M.first", Data: []byte{9}}}
	return p
}

// loaded is a device with the first program, and values that are not the start values.
func loaded(t *testing.T, b *bench) {
	t.Helper()
	if _, err := b.OnlineChange(before()); err != nil { // of a device without a program
		t.Fatal(err)
	}
	method := func(context.Context, server.Call) (server.Result, error) { return server.Result{}, nil }
	read := func(context.Context, server.Request) ([]byte, error) { return []byte{42, 0}, nil }
	must(t, b.SetValues(server.Value{Name: "M.same", Data: []byte{21, 0, 22, 0}}, server.Value{Name: "M.kept", Data: []byte{23, 0}}, server.Value{Name: "M.keptOther", Data: []byte{24, 0, 25, 0}},
		server.Value{Name: "M.other", Data: []byte{26, 0, 27, 0}}, server.Value{Name: "M.holds", Data: []byte{28, 0, 29, 0}}, server.Value{Name: "M.mode", Data: []byte{0, 0}}, server.Value{Name: "M.wide", Data: []byte{30, 0}}, server.Value{Name: "M.bits.x", Data: []byte{1}}),
		b.SetPointer("M.p", "M.same.b"), b.SetPointer("M.lost", "M.gone"),
		b.SetVariant("M.v", adscodec.Variant{Type: "STRING(5)", Value: "5"}), b.SetVariant("M.vgone", adscodec.Variant{Type: "STRING(5)", Value: "6"}),
		b.SetVariant("M.any.v", adscodec.Variant{Type: "STRING(5)", Value: "8"}),
		b.HandleMethod("M.pump", "Stays", method), b.HandleMethod("M.pump", "Changes", method), b.HandleMethod("M.pump", "Takes", method), b.HandleMethod("M.pump", "Goes", method),
		b.HandleSymbol("M.prop", "INT", read, nil), b.HandleSymbol("M.new", "INT", read, nil), b.HandleSymbol("M.structured", "ST_Other", read, nil),
		b.AddArea(adscodec.GroupInput, 2, true), b.SetValueAt(adscodec.Address{Group: adscodec.GroupInput, Offset: 0x1F400, Size: 2}, []byte{7, 7}))
}

func values(t *testing.T, b *bench, want map[string][]byte) {
	t.Helper()
	for name, v := range want {
		if got, err := b.Value(name); err != nil || !slices.Equal(got, v) {
			t.Errorf("%s: % x, %v; want % x", name, got, err, v)
		}
	}
}

func TestOnlineChange(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		loaded(t, b)
		d, ctx := dial(t, b), t.Context()
		version, err := d.Read(ctx, adscodec.GroupSymbolVersion, 0, 1)
		must(t, err)
		handles := map[string]*client.Handle{}
		for _, name := range []string{"M.same", "M.same.b", "M.kept", "M.bits.x", "M.other", "M.other.a", "M.holds", "M.mode", "M.wide", "M.gone", "M.prop", "M.structured", "M.v$", "M.vgone$"} {
			if handles[name], err = d.OpenHandle(ctx, name); err != nil {
				t.Fatal(name, err)
			}
		}
		methods := map[string]uint32{}
		for _, name := range []string{"M.pump#Stays", "M.pump#Changes", "M.pump#Takes", "M.pump#Goes"} {
			methods[name] = numberOf(t, d, name)
		}
		var mu sync.Mutex
		samples := map[string][]string{}
		subscribe := func(what string, open func(context.Context, client.SubscribeRequest, func(client.Sample)) (*client.Subscription, error), r client.SubscribeRequest) *client.Subscription {
			t.Helper()
			s, err := open(ctx, r, func(s client.Sample) {
				mu.Lock()
				defer mu.Unlock()
				samples[what] = append(samples[what], fmt.Sprintf("% x", s.Data))
			})
			if err != nil {
				t.Fatal(what, err)
			}
			return s
		}
		same := subscribe("same", handles["M.same"].Subscribe, client.SubscribeRequest{Length: 4})
		half := subscribe("half", d.Subscribe, client.SubscribeRequest{Group: adscodec.GroupMemory, Offset: placeOf(t, b, "M.same.b"), Length: 1})
		bit := subscribe("bit", handles["M.bits.x"].Subscribe, client.SubscribeRequest{Length: 1})
		area := subscribe("area", d.Subscribe, client.SubscribeRequest{Group: adscodec.GroupInput, Offset: 0x1F400, Length: 2})
		tell := subscribe("version", d.Subscribe, client.SubscribeRequest{Group: adscodec.GroupSymbolVersion, Length: 1})
		subscribe("gone", handles["M.gone"].Subscribe, client.SubscribeRequest{Length: 2})
		subscribe("other", handles["M.other"].Subscribe, client.SubscribeRequest{Length: 4})
		// Bytes of two symbols are of none.
		subscribe("across", d.Subscribe, client.SubscribeRequest{Group: adscodec.GroupMemory, Offset: placeOf(t, b, "M.same"), Length: 6})
		time.Sleep(time.Second)
		synctest.Wait()

		r, err := b.OnlineChange(after())
		if err != nil {
			t.Fatal(err)
		}
		if want := (server.Replaced{Methods: []string{"M.pump#Changes", "M.pump#Goes", "M.pump#Takes"}, Symbols: []string{"M.new", "M.structured"}, Handles: 10, Subscriptions: 3}); !reflect.DeepEqual(r, want) {
			t.Errorf("%+v", r)
		}
		values(t, b, map[string][]byte{"M.same": {21, 0, 22, 0}, "M.kept": {23, 0}, "M.keptOther": {14, 0, 15, 0}, "M.other": {16, 0, 26, 0}, "M.holds": {0, 0, 0, 0}, "M.mode": {1, 0}, "M.wide": {18, 0, 0, 0}, "M.first": {9}, "M.bits.x": {1}, "M.p^": {22, 0}, "M.lost": make([]byte, 8)})
		if _, err := b.Value("M.gone"); err == nil {
			t.Error("M.gone is there")
		}
		if v, err := b.ValueAt(adscodec.Address{Group: adscodec.GroupInput, Offset: 0x1F400, Size: 2}); err != nil || !slices.Equal(v, []byte{7, 7}) {
			t.Error("the inputs:", v, err)
		}
		if now, err := d.Read(ctx, adscodec.GroupSymbolVersion, 0, 1); err != nil || !slices.Equal(now, version) {
			t.Error("the symbol version:", now, err)
		}
		if v, err := b.Variant("M.v"); err != nil || v.Value != "5" {
			t.Error(v, err)
		}

		if v, err := b.Variant("M.any.v"); err != nil || v.Value != "8" {
			t.Error(v, err)
		}
		time.Sleep(time.Second)
		must(t, handles["M.same.b"].Write(ctx, []byte{33, 0}))
		values(t, b, map[string][]byte{"M.same": {21, 0, 33, 0}})
		for name, want := range map[string][]byte{"M.same": {21, 0, 33, 0}, "M.kept": {23, 0}, "M.other.a": {26, 0}, "M.bits.x": {1}, "M.prop": {42, 0}} {
			if v, err := handles[name].Read(ctx); err != nil || !slices.Equal(v, want) {
				t.Errorf("%s: % x, %v", name, v, err)
			}
		}
		if v, err := d.Read(ctx, adscodec.GroupValueByHandle, numberOf(t, d, "M.v$"), 100); err != nil || len(v) == 0 {
			t.Error(v, err)
		}
		// A handle that ended says so until the client releases it, whatever it is used for.
		for _, name := range []string{"M.other", "M.holds", "M.mode", "M.wide", "M.gone", "M.structured", "M.vgone$"} {
			h := handles[name]
			_, err := h.Read(ctx)
			code(t, name, err, adscodec.CodeSymbolVersionInvalid)
			code(t, name, h.Write(ctx, make([]byte, h.Symbol().Size)), adscodec.CodeSymbolVersionInvalid)
			_, err = h.Subscribe(ctx, client.SubscribeRequest{Length: 1}, func(client.Sample) {})
			code(t, name, err, adscodec.CodeSymbolVersionInvalid)
		}
		for name, want := range map[string]adscodec.ReturnCode{"M.pump#Stays": 0, "M.pump#Changes": adscodec.CodeSymbolVersionInvalid, "M.pump#Takes": adscodec.CodeSymbolVersionInvalid, "M.pump#Goes": adscodec.CodeSymbolVersionInvalid} {
			_, err := d.ReadWrite(ctx, adscodec.GroupValueByHandle, methods[name], 0, []byte{1, 0})
			if want == 0 && err != nil || want != 0 && !errors.Is(err, want) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if r, err := b.OnlineChange(after()); err != nil || r.Handles != 0 || r.Subscriptions != 0 {
			t.Errorf("the same program again: %+v, %v", r, err)
		}
		for _, n := range methods {
			must(t, d.Write(ctx, adscodec.GroupReleaseHandle, 0, adscodec.AppendHandle(nil, n)))
		}
		for name, h := range handles {
			if err := h.Close(ctx); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}

		time.Sleep(time.Second)
		must(t, b.SetValue("M.same", []byte{1, 1, 1, 1}), b.SetValue("M.bits.x", []byte{0}))
		time.Sleep(time.Second)
		synctest.Wait()
		for _, s := range []*client.Subscription{same, half, bit, area, tell} {
			if s.Err() != nil {
				t.Error(s.Err())
			}
			must(t, s.Unsubscribe(ctx))
		}
		mu.Lock()
		defer mu.Unlock()
		delete(samples, "version")
		if want := map[string][]string{"same": {"15 00 16 00", "15 00 21 00", "01 01 01 01"}, "half": {"16", "21", "01"}, "bit": {"01", "00"}, "area": {"07 07"}, "gone": {"00 00", ""}, "other": {"1a 00 1b 00", ""}, "across": {"15 00 16 00 17 00", ""}}; !reflect.DeepEqual(samples, want) {
			t.Errorf("%v", samples)
		}
	})
}

func placeOf(t *testing.T, b *bench, name string) uint32 {
	t.Helper()
	s, ok := b.Lookup(name)
	if !ok {
		t.Fatal(name)
	}
	return s.Offset
}

func numberOf(t *testing.T, d *client.Device, name string) uint32 {
	t.Helper()
	b, err := d.ReadWrite(t.Context(), adscodec.GroupHandleByName, 0, 4, []byte(name+"\x00"))
	must(t, err)
	h, err := adscodec.ParseHandle(b)
	must(t, err)
	return h
}

func TestRestart(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		loaded(t, b)
		d, ctx := dial(t, b), t.Context()
		version, err := d.Read(ctx, adscodec.GroupSymbolVersion, 0, 1)
		must(t, err)
		h, err := d.Open(ctx, "M.same")
		must(t, err)
		s, err := h.Subscribe(ctx, client.SubscribeRequest{Length: 4}, func(client.Sample) {})
		must(t, err)
		r, err := b.Restart(after())
		if err != nil || r.Handles != 1 || r.Subscriptions != 1 || len(r.Methods) != 3 || len(r.Symbols) != 2 {
			t.Errorf("%+v, %v", r, err)
		}
		<-s.Done()
		if _, err := h.Read(ctx); err == nil {
			t.Error("the connection is still there")
		}
		values(t, b, map[string][]byte{"M.same": {11, 0, 12, 0}, "M.kept": {23, 0}, "M.keptOther": {14, 0, 15, 0}, "M.other": {16, 0, 17, 0}, "M.first": {9}, "M.p": make([]byte, 8)})
		if v, err := b.Variant("M.v"); err != nil || v.Type != "" {
			t.Error(v, err)
		}
		again := dial(t, b)
		if now, err := again.Read(ctx, adscodec.GroupSymbolVersion, 0, 1); err != nil || slices.Equal(now, version) {
			t.Error("the symbol version:", now, err)
		}
		if v, err := client.Read[int64](ctx, again, "M.prop"); err != nil || v != 42 {
			t.Error(v, err)
		}
		synctest.Wait()
		b.mu.Lock()
		defer b.mu.Unlock()
		if !slices.ContainsFunc(b.events, func(e server.Event) bool {
			return e.Kind == server.ConnectionClosed && e.Cause == server.CauseApplication && strings.Contains(e.Reason, "restarted")
		}) {
			t.Errorf("%+v", b.events)
		}
	})
}

// A program that is not valid changes nothing.
func TestReplaceRefused(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		loaded(t, b)
		d, ctx := dial(t, b), t.Context()
		h, err := d.Open(ctx, "M.gone")
		must(t, err)
		for what, change := range map[string]func(*server.Program){
			"a type":   func(p *server.Program) { p.Types[0].Name = "" },
			"a symbol": func(p *server.Program) { p.Symbols[0].Name = "" },
			"a value":  func(p *server.Program) { p.Values[0].Data = nil },
			"set":      func(p *server.Program) { p.Set = []server.Value{{Name: "M.gone", Data: []byte{0, 0}}} },
		} {
			p := after()
			change(&p)
			for _, replace := range []func(server.Program) (server.Replaced, error){b.Restart, b.OnlineChange} {
				if r, err := replace(p); err == nil || !reflect.DeepEqual(r, server.Replaced{}) {
					t.Errorf("%s: %+v, %v", what, r, err)
				}
			}
		}
		values(t, b, map[string][]byte{"M.same": {21, 0, 22, 0}, "M.gone": {0, 0}, "M.other": {26, 0, 27, 0}})
		if v, err := b.Variant("M.vgone"); err != nil || v.Value != "6" {
			t.Error(v, err)
		}
		must(t, h.Write(ctx, []byte{1, 0}), client.WriteVariant(ctx, d, "M.vgone", adscodec.Variant{Type: "STRING(5)", Value: "7"}))
	})
}

// Clients that read, write and subscribe while the program changes get values of one
// program or an error, in a router too.
func TestReplaceWhileClientsWork(t *testing.T) {
	leakcheck.Check(t)
	ln := pipe.Listen("192.0.2.10:48898")
	r, err := server.NewRouter(server.WithRoute(clientID, clientIP))
	must(t, err)
	b, err := server.New(plc)
	must(t, err)
	// Each program has the value of the symbol that names its layout.
	program := func(n int) server.Program {
		p := server.Program{Writable: true, Symbols: []adscodec.Symbol{symbolOf("M.n", "INT", 2, 0), symbolOf("M.kept", "DINT", 4, 0)}, Set: []server.Value{{Name: "M.n", Data: []byte{byte(n), 0}}}}
		if n%2 == 1 {
			slices.Reverse(p.Symbols)
		}
		return p
	}
	_, err = b.OnlineChange(program(0))
	must(t, err, r.Add(b))
	served := make(chan error, 1)
	go func() { served <- r.Serve(ln) }()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	stop, set := make(chan struct{}), make(chan struct{})
	var all, writing sync.WaitGroup
	for i := range 4 {
		c, err := client.Dial(ctx, "plc", client.WithDialer(ln.Dialer(fmt.Sprintf("192.0.2.20:%d", 5000+i))))
		must(t, err)
		d := c.Device(plc)
		kept, err := d.Open(ctx, "M.kept")
		must(t, err)
		_, err = kept.Subscribe(ctx, client.SubscribeRequest{Length: 4, Cycle: time.Millisecond}, func(s client.Sample) {
			if s.Data[0] != s.Data[3] {
				t.Errorf("% x", s.Data)
			}
		})
		must(t, err)
		all.Add(1)
		writing.Add(1)
		go func() {
			defer all.Done()
			defer func() { _ = c.Close(); <-c.Done() }()
			var opened []*client.Handle // at any moment of a change, and right after all of them
			defer func() {
				<-set
				for _, h := range opened {
					if v, err := h.Read(ctx); err != nil || v[0] != 0xAA {
						t.Errorf("% x, %v", v, err)
					}
				}
			}()
			defer writing.Done()
			for n := byte(1); ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				if err := kept.Write(ctx, []byte{n, n, n, n}); err != nil && !errors.Is(err, adscodec.CodeSymbolVersionInvalid) {
					t.Error(err)
					return
				}
				if v, err := kept.Read(ctx); err != nil || v[0] != v[3] {
					t.Errorf("% x, %v", v, err)
					return
				}
				if len(opened) < 1000 {
					h, err := d.OpenHandle(ctx, "M.kept")
					if err != nil {
						t.Error(err)
						return
					}
					opened = append(opened, h)
				}
				h, err := d.OpenHandle(ctx, "M.n")
				if err != nil {
					t.Error(err)
					return
				}
				if v, err := h.Read(ctx); err == nil && v[1] != 0 || err != nil && !errors.Is(err, adscodec.CodeSymbolVersionInvalid) {
					t.Errorf("% x, %v", v, err)
				}
				if err := h.Close(ctx); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	for n := range 200 {
		if _, err := b.OnlineChange(program(n % 100)); err != nil {
			t.Error(err)
		}
	}
	close(stop)
	writing.Wait()
	must(t, b.SetValue("M.kept", []byte{0xAA, 0xAA, 0xAA, 0xAA}))
	close(set)
	all.Wait()
	must(t, r.Close(), r.Wait(ctx))
	<-served
	if s := r.Stats(); s.Memory != 0 {
		t.Errorf("%+v", s)
	}
}
