// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/internal/transport"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

var (
	far       = ams.Addr{NetID: ams.NetID{198, 51, 100, 5, 1, 1}, Port: 851} // the device on another machine
	gatewayID = ams.NetID{192, 0, 2, 10, 1, 9}
	otherID   = ams.NetID{192, 0, 2, 21, 1, 1}
	other     = ams.Addr{NetID: otherID, Port: 33000}
	otherIP   = netip.MustParseAddr("192.0.2.21")
	farIP     = "198.51.100.5"
)

// rule lets both clients do everything at the port of far, and at that of its files.
func rule(access server.Access) server.ForwardRule {
	return server.ForwardRule{Clients: []ams.NetID{clientID, otherID}, Ports: []uint16{far.Port, adscodec.PortSystemService}, Access: access}
}

// gateway is a router that forwards to far.
type gateway struct {
	*routed
	dials *atomic.Int32
}

func forwarded(t *testing.T, opts []server.Option, f server.Forwarding, test func(t *testing.T, g gateway)) {
	t.Helper()
	route(t, append([]server.Option{server.WithRoute(otherID, otherIP)}, opts...), func(t *testing.T, r *routed) {
		g := gateway{r, new(atomic.Int32)}
		f.Target, f.Source = far.NetID, gatewayID
		if f.Address == "" {
			f.Address = farIP
		}
		if dial := f.Dial; dial != nil {
			f.Dial = func(ctx context.Context, n, a string) (net.Conn, error) { g.dials.Add(1); return dial(ctx, n, a) }
		}
		if err := r.Forward(f); err != nil {
			t.Fatal(err)
		}
		test(t, g)
	})
}

// atDevice is forwarded with a server of this package as the device.
//
// A function in through is called for each connection to the device, with what makes it.
func atDevice(t *testing.T, f server.Forwarding, opts []server.Option, test func(t *testing.T, g gateway, d *server.Server), through ...func(ctx context.Context, dial func(context.Context) (net.Conn, error)) (net.Conn, error)) {
	t.Helper()
	atDeviceWith(t, nil, f, opts, test, through...)
}

// atDeviceWith is atDevice with options for the router.
func atDeviceWith(t *testing.T, router []server.Option, f server.Forwarding, opts []server.Option, test func(t *testing.T, g gateway, d *server.Server), through ...func(ctx context.Context, dial func(context.Context) (net.Conn, error)) (net.Conn, error)) {
	t.Helper()
	ln := new(pipe.Listener)
	f.Dial = func(ctx context.Context, n, a string) (net.Conn, error) {
		dial := func(ctx context.Context) (net.Conn, error) { return ln.Dialer("192.0.2.10:40000")(ctx, n, a) }
		if len(through) > 0 {
			return through[0](ctx, dial)
		}
		return dial(ctx)
	}
	forwarded(t, router, f, func(t *testing.T, g gateway) {
		*ln = *pipe.Listen(farIP + ":48898")
		d, err := server.New(far, append([]server.Option{server.WithRoute(gatewayID, netip.MustParseAddr("192.0.2.10"))}, opts...)...)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"Main.x", "Main.y"} {
			if err := d.AddSymbol(server.Symbol{Name: name, Type: "INT", Writable: true, Data: []byte{7, 0}}); err != nil {
				t.Fatal(err)
			}
		}
		served := make(chan error, 1)
		go func() { served <- d.Serve(ln) }()
		test(t, g, d)
		_ = d.Close()
		<-served
		<-d.Done()
	})
}

// scripted is forwarded with a device that the test plays: conns has its connections.
func scripted(t *testing.T, opts []server.Option, f server.Forwarding, test func(t *testing.T, g gateway, conns chan rawProgram)) {
	t.Helper()
	var conns chan rawProgram
	f.Dial = func(context.Context, string, string) (net.Conn, error) {
		a, b := pipe.Conns("192.0.2.10:40000", farIP+":48898")
		conns <- play(t, b)
		return a, nil
	}
	forwarded(t, opts, f, func(t *testing.T, g gateway) {
		conns = make(chan rawProgram, 100)
		test(t, g, conns)
	})
}

func (g gateway) dial(t *testing.T, as ams.Addr, opts ...client.Option) *client.Client {
	t.Helper()
	ip := netip.AddrFrom4([4]byte(as.NetID[:4]))
	c, err := client.Dial(t.Context(), "192.0.2.10", append([]client.Option{client.WithLocalAddr(as), client.WithDialer(g.ln.Dialer(ip.String() + ":50000"))}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// raw is a client that the test plays.
func (g gateway) raw(t *testing.T, as ams.Addr) rawProgram {
	t.Helper()
	c, err := g.ln.Dialer(netip.AddrFrom4([4]byte(as.NetID[:4])).String()+":50000")(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	return play(t, c)
}

func (g gateway) all() []server.Event {
	synctest.Wait()
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.events)
}

func (g gateway) count(kind server.EventKind) (n int) {
	for _, e := range g.all() {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// Everything that a client does with a device works through the router, over one
// connection, and the device sees the router only.
func TestForward(t *testing.T) {
	atDevice(t, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, nil, func(t *testing.T, g gateway, d *server.Server) {
		ctx := t.Context()
		a, b := g.dial(t, source), g.dial(t, other)
		defer shut(t, a)
		defer shut(t, b)
		da, db := a.Device(far), b.Device(far)
		if st, err := da.State(ctx); err != nil || st.ADS != adscodec.StateRun {
			t.Fatal(st, err)
		}
		if i, err := db.Info(ctx); err != nil || i.Name != "go-ads" {
			t.Fatal(i, err)
		}
		samples := make(chan client.Sample, 10)
		hx, err := da.Open(ctx, "Main.x")
		if err != nil {
			t.Fatal(err)
		}
		sub, err := hx.Subscribe(ctx, client.SubscribeRequest{Length: 2}, func(s client.Sample) { samples <- s })
		if err != nil {
			t.Fatal(err)
		}
		if s := <-samples; s.Data[0] != 7 {
			t.Error(s)
		}
		h, err := db.Open(ctx, "Main.x")
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write(ctx, []byte{9, 0}); err != nil {
			t.Fatal(err)
		}
		if s := <-samples; s.Data[0] != 9 {
			t.Error(s)
		}
		// Sums, with handles in them.
		values, err := client.ReadMany[any](ctx, da, []string{"Main.x", "Main.y"})
		if err != nil || len(values) != 2 || values[0] != int64(9) || values[1] != int64(7) {
			t.Error(values, err)
		}
		synctest.Wait()
		for _, c := range d.Clients() {
			if c.Client.NetID != gatewayID {
				t.Error("the device sees", c.Client)
			}
		}
		if n := g.dials.Load(); n != 1 || d.Stats().Connections != 1 {
			t.Error(n, "connections")
		}
		if !slices.ContainsFunc(g.all(), func(e server.Event) bool {
			return e.Kind == server.ChangeDone && e.Source == other && e.Target == far && e.Group == adscodec.GroupValueByHandle
		}) {
			t.Error("no event tells who wrote")
		}
		if err := sub.Unsubscribe(ctx); err != nil {
			t.Error(err)
		}
		if err := h.Close(ctx); err != nil {
			t.Error(err)
		}
		if err := db.WriteControl(ctx, adscodec.StateStop, 0, nil); !errors.Is(err, adscodec.CodeServiceNotSupported) {
			t.Error("the code of the device:", err)
		}
	})
}

// When a client goes, the device has nothing of it any more.
func TestForwardedClientEnds(t *testing.T) {
	atDevice(t, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, nil, func(t *testing.T, g gateway, d *server.Server) {
		a, b := g.dial(t, source), g.dial(t, other)
		defer shut(t, b)
		ctx := t.Context()
		ha, err := a.Device(far).Open(ctx, "Main.x")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ha.Subscribe(ctx, client.SubscribeRequest{Length: 2}, func(client.Sample) {}); err != nil {
			t.Fatal(err)
		}
		hb, err := b.Device(far).Open(ctx, "Main.y")
		if err != nil {
			t.Fatal(err)
		}
		held := func(s []server.ClientInfo) (handles, subs int) {
			for _, c := range s {
				handles, subs = handles+c.Handles, subs+c.Subscriptions
			}
			return handles, subs
		}
		synctest.Wait()
		h, s := held(d.Clients())
		if gh, gs := held(g.Clients()); h != gh || s != gs || s != 1 || h != 2 {
			t.Error(h, s, gh, gs)
		}
		if err := a.Close(); err != nil {
			t.Error(err)
		}
		<-a.Done()
		synctest.Wait()
		if h, s := held(d.Clients()); h != 1 || s != 0 {
			t.Error("left at the device:", h, s)
		}
		if _, err := hb.Read(ctx); err != nil {
			t.Error("the other client:", err)
		}
		id := g.Clients()[0].ConnID
		if !g.ReleaseClient(id, other) || g.ReleaseClient(id, other) {
			t.Error("ReleaseClient")
		}
		synctest.Wait()
		if h, _ := held(d.Clients()); h != 0 {
			t.Error("left at the device:", h)
		}
	})
}

// Observe permits a list, also inside sums, and every refusal says so.
func TestForwardObserve(t *testing.T) {
	r := rule(server.Observe)
	r.Groups = []uint32{0x1234}
	atDevice(t, server.Forwarding{Rules: []server.ForwardRule{r}}, nil, func(t *testing.T, g gateway, d *server.Server) {
		ctx := t.Context()
		reads := 0
		for _, group := range []uint32{0x1234, 0x1235} {
			if err := d.HandleRead(group, func(context.Context, server.Request) ([]byte, error) { reads++; return []byte{1}, nil }); err != nil {
				t.Fatal(err)
			}
		}
		c := g.dial(t, source)
		defer shut(t, c)
		dev := c.Device(far)
		h, err := dev.Open(ctx, "Main.x")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.ReadMany[any](ctx, dev, []string{"Main.x", "Main.y"}); err != nil {
			t.Error(err)
		}
		if _, err := dev.Symbols(ctx); err != nil {
			t.Error(err)
		}
		if _, err := dev.Read(ctx, 0x1234, 0, 1); err != nil || reads != 1 {
			t.Error(err, reads)
		}
		denied := map[string]error{
			"a write":                  h.Write(ctx, []byte{1, 0}),
			"a write by name":          client.Write[any](ctx, dev, "Main.x", 1),
			"a control command":        dev.WriteControl(ctx, adscodec.StateStop, 0, nil),
			"an unknown index group":   second2(dev.Read(ctx, 0x1235, 0, 1)),
			"a ReadWrite by handle":    second2(dev.ReadWrite(ctx, adscodec.GroupValueByHandle, 1, 2, []byte{1})),
			"a write in a sum":         second2(dev.SumWrite(ctx, []adscodec.WriteRequest{{Group: adscodec.GroupMemory, Data: []byte{1}}})),
			"a read in a sum":          second2(dev.SumRead(ctx, []adscodec.ReadRequest{{Group: 0x1234, Length: 1}, {Group: 0x1235, Length: 1}})),
			"a file":                   second2(c.Device(ams.Addr{NetID: far.NetID, Port: adscodec.PortSystemService}).ReadWrite(ctx, adscodec.GroupFileOpen, 1, 4, []byte("a"))),
			"a subscription":           second2(dev.Subscribe(ctx, client.SubscribeRequest{Group: 0x1235, Length: 1, Mode: adscodec.TransOnChange}, func(client.Sample) {})),
			"a start of a program":     dev.Write(ctx, adscodec.GroupStartProgram, 0, []byte("x")),
			"a sum inside a sum":       second2(dev.SumReadWrite(ctx, []adscodec.ReadWriteRequest{{Group: adscodec.GroupSumWrite, Offset: 1, ReadLength: 4, Data: make([]byte, 12)}})),
			"a sum as another command": second2(dev.Read(ctx, adscodec.GroupSumWrite, 1, 1)),
		}
		for what, err := range denied {
			if !errors.Is(err, adscodec.CodeAccessDenied) {
				t.Errorf("%s: %v", what, err)
			}
		}
		if reads != 1 {
			t.Error("the device got a request that was refused")
		}
		if n := g.count(server.ForwardRefused); n != len(denied) {
			t.Error(n, "events for", len(denied), "refusals")
		}
		if n := g.count(server.ChangeDone) + g.count(server.ChangeRefused); n != 0 {
			t.Error(n, "events of changes")
		}
		if err := h.Close(ctx); err != nil {
			t.Error(err)
		}
	})
}

func second2[T any](_ T, err error) error { return err }

// Nobody finds out what is behind the router without a rule.
func TestForwardRules(t *testing.T) {
	only := server.ForwardRule{Clients: []ams.NetID{clientID}, Ports: []uint16{far.Port}, Access: server.Full}
	locked := server.ForwardRule{Clients: []ams.NetID{clientID}, Ports: []uint16{852}, Access: server.Full, SecureOnly: true}
	scripted(t, nil, server.Forwarding{Rules: []server.ForwardRule{only, locked}}, func(t *testing.T, g gateway, _ chan rawProgram) {
		c, o := g.dial(t, source), g.dial(t, other)
		defer shut(t, c)
		defer shut(t, o)
		at := func(c *client.Client, id ams.NetID, port uint16) error {
			_, err := c.Device(ams.Addr{NetID: id, Port: port}).State(t.Context())
			return err
		}
		nowhere := ams.NetID{198, 51, 100, 9, 1, 1}
		for _, x := range []struct {
			err  error
			want adscodec.ReturnCode
		}{
			{at(o, far.NetID, far.Port), adscodec.CodeTargetMachineNotFound}, {at(o, nowhere, far.Port), adscodec.CodeTargetMachineNotFound},
			{at(c, far.NetID, 853), adscodec.CodeTargetPortNotFound}, {at(c, far.NetID, 852), adscodec.CodeAccessDenied},
		} {
			if !errors.Is(x.err, x.want) {
				t.Errorf("%v, want %v", x.err, x.want)
			}
		}
		if n := g.dials.Load(); n != 0 {
			t.Error("the router connected for a refused request")
		}
	})
}

func TestForwardInvalid(t *testing.T) {
	r, err := server.NewRouter(server.InsecureAllowAnyClient())
	if err != nil {
		t.Fatal(err)
	}
	good := server.Forwarding{Target: far.NetID, Address: farIP, Source: gatewayID, Rules: []server.ForwardRule{rule(server.Full)}}
	if err := r.Add(device(t, plc, 1)); err != nil {
		t.Fatal(err)
	}
	for what, change := range map[string]func(*server.Forwarding){
		"no target":        func(f *server.Forwarding) { f.Target = ams.NetID{} },
		"no source":        func(f *server.Forwarding) { f.Source = ams.NetID{} },
		"to itself":        func(f *server.Forwarding) { f.Source = f.Target },
		"no address":       func(f *server.Forwarding) { f.Address = "" },
		"negative":         func(f *server.Forwarding) { f.Timeout = -1 },
		"no rules":         func(f *server.Forwarding) { f.Rules = nil },
		"names no client":  func(f *server.Forwarding) { f.Rules[0].Clients = nil },
		"names no client ": func(f *server.Forwarding) { f.Rules[0].Ports = nil },
		"is zero":          func(f *server.Forwarding) { f.Rules[0].Ports = []uint16{0} },
		"is zero ":         func(f *server.Forwarding) { f.Rules[0].Clients = []ams.NetID{{}} },
		"does not say":     func(f *server.Forwarding) { f.Rules[0].Access = 0 },
		"and full access":  func(f *server.Forwarding) { f.Rules[0].Groups = []uint32{1} },
		"its parts count": func(f *server.Forwarding) {
			f.Rules[0].Access, f.Rules[0].Groups = server.Observe, []uint32{adscodec.GroupSumRead}
		},
		"two rules":    func(f *server.Forwarding) { f.Rules = append(f.Rules, f.Rules[0]) },
		"has a device": func(f *server.Forwarding) { f.Target = plc.NetID },
		"certificate":  func(f *server.Forwarding) { f.TLS = &secure.Client{} },
	} {
		f := good
		f.Rules = []server.ForwardRule{rule(server.Full)}
		change(&f)
		if err := r.Forward(f); !errors.Is(err, server.ErrForwarding) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := r.Forward(good); err != nil {
		t.Fatal(err)
	}
	for _, f := range []server.Forwarding{good, {Target: gatewayID, Source: otherID}, {Target: otherID, Source: far.NetID}} {
		f.Address, f.Rules = farIP+":48898", good.Rules
		if err := r.Forward(f); !errors.Is(err, server.ErrForwarding) {
			t.Error(f.Target, err)
		}
	}
	if err := r.Add(device(t, far, 1)); !errors.Is(err, server.ErrDevice) {
		t.Error(err)
	}
	if err := r.ServeLocal(pipe.Listen("127.0.0.1:1"), far.NetID); err == nil || errors.Is(err, server.ErrClosed) {
		t.Error(err)
	}
	if err := r.StopForwarding(far.NetID); err != nil {
		t.Error(err)
	}
	if err := r.StopForwarding(far.NetID); !errors.Is(err, server.ErrForwarding) {
		t.Error(err)
	}
	_ = r.Close()
	if err := r.Forward(good); !errors.Is(err, server.ErrClosed) {
		t.Error(err)
	}
}

// ok is the answer to a request, with a code of 0 in front of the data.
func (p rawProgram) ok(f rawFrame, data []byte) {
	p.send(returned(f.Header, f.InvokeID), append(make([]byte, 4), data...))
}

func counted(b []byte) []byte { b, _ = adscodec.AppendCounted(nil, b); return b }

func readBy(handle uint32) []byte {
	return adscodec.ReadRequest{Group: adscodec.GroupValueByHandle, Offset: handle, Length: 2}.Append(nil)
}

func writeBy(handle uint32) []byte {
	b, _ := adscodec.WriteRequest{Group: adscodec.GroupValueByHandle, Offset: handle, Data: []byte{1, 0}}.Append(nil)
	return b
}

func byName() []byte {
	b, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("Main.x\x00")}.Append(nil)
	return b
}

func addX() []byte {
	b, _ := adscodec.AddNotificationRequest{Group: adscodec.GroupMemory, Length: 2, Mode: adscodec.TransOnChange}.Append(nil)
	return b
}

func to(cmd uint16, id uint32, from ams.Addr) ams.Header {
	return ams.Header{Source: from, Target: far, Command: cmd, InvokeID: id}
}

// handleOf gets a handle for a client, from a device that says dev.
func handleOf(t *testing.T, c, d rawProgram, as ams.Addr, dev uint32) (uint32, rawFrame) {
	t.Helper()
	c.send(to(adscodec.CmdReadWrite, 77, as), byName())
	f := d.next()
	d.ok(f, counted(adscodec.AppendHandle(nil, dev)))
	a := c.next()
	if a.Source != far || a.Target != as || a.InvokeID != 77 || len(a.data) != 12 {
		t.Fatalf("%+v", a)
	}
	n, _ := adscodec.ParseHandle(a.data[8:])
	return n, f
}

func codeOf(t *testing.T, f rawFrame) adscodec.ReturnCode {
	t.Helper()
	if f.ErrorCode != 0 {
		return adscodec.ReturnCode(f.ErrorCode)
	}
	code, _, err := adscodec.SplitResult(f.data)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

// A handle is of no use to another client, alone or in a sum, although the device would
// take it.
func TestForwardedHandles(t *testing.T) {
	scripted(t, nil, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, func(t *testing.T, g gateway, conns chan rawProgram) {
		a, b := g.raw(t, source), g.raw(t, other)
		a.send(to(adscodec.CmdReadState, 1, source), nil)
		d := <-conns
		d.ok(d.next(), []byte{5, 0, 0, 0})
		a.next()
		mine, fa := handleOf(t, a, d, source, 0xAA)
		yours, fb := handleOf(t, b, d, other, 0xAA) // the same for both
		if mine == yours || fa.Source.Port == fb.Source.Port || fa.Source.NetID != gatewayID {
			t.Error(mine, yours, fa.Source, fb.Source)
		}
		release := func(h uint32) []byte { return releaseHandle(h) }
		sumRead := func(h ...uint32) []byte {
			var items []adscodec.ReadRequest
			for _, h := range h {
				items = append(items, adscodec.ReadRequest{Group: adscodec.GroupValueByHandle, Offset: h, Length: 2})
			}
			x, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupSumRead, Offset: uint32(len(h)), ReadLength: uint32(6 * len(h)), Data: adscodec.AppendSumReadRequest(nil, items)}.Append(nil)
			return x
		}
		add := func(h uint32) []byte {
			x, _ := adscodec.AddNotificationRequest{Group: adscodec.GroupValueByHandle, Offset: h, Length: 2}.Append(nil)
			return x
		}
		for _, x := range []struct {
			cmd  uint16
			data func(uint32) []byte
		}{
			{adscodec.CmdRead, readBy}, {adscodec.CmdWrite, writeBy}, {adscodec.CmdWrite, release}, {adscodec.CmdAddNotification, add},
		} {
			b.send(to(x.cmd, 9, other), x.data(mine))
			if c := codeOf(t, b.next()); c != adscodec.CodeAccessDenied {
				t.Errorf("command %d with the handle of another client: %v", x.cmd, c)
			}
			b.send(to(x.cmd, 9, other), x.data(12345))
			if c := codeOf(t, b.next()); c != adscodec.CodeSymbolNotFound {
				t.Errorf("command %d with a handle of nobody: %v", x.cmd, c)
			}
		}
		b.send(to(adscodec.CmdDeleteNotification, 9, other), adscodec.AppendHandle(nil, yours))
		if c := codeOf(t, b.next()); c != adscodec.CodeInvalidNotifyHandle {
			t.Error("the handle of a symbol is none of a subscription:", c)
		}
		d.silent("a refused request reached the device")
		// The own one arrives as that of the device, in a sum too.
		b.send(to(adscodec.CmdReadWrite, 9, other), sumRead(yours, yours))
		f := d.next()
		r, err := adscodec.ParseReadWriteRequest(f.data)
		if err != nil {
			t.Fatal(err)
		}
		items, err := adscodec.ParseSumReadRequest(r.Data, 2)
		if err != nil || items[0].Offset != 0xAA || items[1].Offset != 0xAA {
			t.Error(items, err)
		}
		d.ok(f, counted(make([]byte, 12)))
		b.next()
		// While somebody else has the same handle at the device, the end of a client does not release it.
		_ = a.Close()
		d.silent("the handle of the other client was released")
		b.send(to(adscodec.CmdWrite, 9, other), release(yours))
		f = d.next()
		if w, err := adscodec.ParseWriteRequest(f.data); err != nil || w.Data[0] != 0xAA {
			t.Error(w, err)
		}
		d.ok(f, nil)
		b.next()
		b.send(to(adscodec.CmdRead, 9, other), readBy(yours))
		if c := codeOf(t, b.next()); c != adscodec.CodeSymbolNotFound {
			t.Error("after the release:", c)
		}
	})
}

// When the connection is lost, the device may keep everything: nothing of before leads
// anywhere after it, and the outcome of each request is what is known about it.
func TestDeviceLost(t *testing.T) {
	scripted(t, nil, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, func(t *testing.T, g gateway, conns chan rawProgram) {
		a := g.raw(t, source)
		a.send(to(adscodec.CmdAddNotification, 1, source), addX())
		d := <-conns
		f := d.next()
		d.ok(f, adscodec.AppendHandle(nil, 0x55))
		first := f.Source
		sub, _ := adscodec.ParseHandle(a.next().data[4:])
		h, _ := handleOf(t, a, d, source, 0xAA)
		time.Sleep(2 * time.Second)
		a.send(to(adscodec.CmdWrite, 5, source), writeBy(h))
		d.next() // the device has it, and does not answer
		_ = d.Close()

		// No answer to the write, and a sample without data.
		end := a.next()
		n, err := adscodec.ParseNotification(end.data, false)
		if err != nil || end.Command != adscodec.CmdNotification || end.Source != far {
			t.Fatalf("%+v %v", end, err)
		}
		for s := range n.Samples() {
			if s.Handle != sub || len(s.Data) != 0 {
				t.Error(s)
			}
		}
		a.silent("something came for a write whose outcome is unknown")
		if g.count(server.ChangeUnknown) != 1 || g.count(server.DeviceLost) != 1 {
			t.Error(g.all())
		}

		// The next request connects again. The device still has all of the time before.
		a.send(to(adscodec.CmdReadState, 6, source), nil)
		d = <-conns
		f = d.next()
		if f.Source == first {
			t.Error("the port of before")
		}
		d.ok(f, []byte{5, 0, 0, 0})
		a.next()
		d.silent("the router repeated something")
		for _, p := range []ams.Addr{first, f.Source} { // samples of the old subscription
			body, _ := adscodec.AppendNotification(nil, []adscodec.Sample{{Handle: 0x55, Time: time.Now(), Data: []byte{1, 0}}})
			d.send(ams.Header{Source: far, Target: p, Command: adscodec.CmdNotification}, body)
		}
		d.send(returned(ams.Header{Source: first, Target: far, Command: adscodec.CmdWrite}, 3), make([]byte, 4))
		a.silent("a frame of the connection before")
		for cmd, data := range map[uint16][]byte{adscodec.CmdRead: readBy(h), adscodec.CmdWrite: writeBy(h)} {
			a.send(to(cmd, 7, source), data)
			if c := codeOf(t, a.next()); c != adscodec.CodeSymbolNotFound {
				t.Error("a handle of before:", c)
			}
		}
		if again, _ := handleOf(t, a, d, source, 0xAA); again == h {
			t.Error("a number was given twice")
		}
		if u := g.Stats().Unrouted; u != 3 {
			t.Error(u, "frames dropped, want 3")
		}
	})
}

// A request that was not sent says so. Nobody connects again and again, and a command does
// not leave after its caller has given up.
func TestNotSent(t *testing.T) {
	var refuse atomic.Bool
	refuse.Store(true)
	var conns chan net.Conn
	f := server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		if refuse.Load() {
			return nil, errors.New("refused")
		}
		a, b := pipe.Conns("192.0.2.10:40000", farIP+":48898")
		conns <- b
		return a, nil
	}}
	forwarded(t, nil, f, func(t *testing.T, g gateway) {
		conns = make(chan net.Conn, 10)
		a := g.raw(t, source)
		write := func(id uint32) { a.send(to(adscodec.CmdWrite, id, source), slices.Clone(memoryWrite)) }
		for id := range uint32(3) {
			write(id)
			if x := a.next(); codeOf(t, x) != adscodec.CodeHostUnreachable || x.InvokeID != id {
				t.Errorf("%+v", x)
			}
		}
		if n := g.dials.Load(); n != 1 {
			t.Error(n, "attempts at once")
		}
		time.Sleep(time.Second)
		refuse.Store(false)
		write(4)
		b := <-conns // a device that does not read: the first request blocks, the second one waits
		synctest.Wait()
		write(5)
		time.Sleep(3 * time.Second)
		d := play(t, b)
		if x := d.next(); x.Command != adscodec.CmdWrite {
			t.Errorf("%+v", x)
		}
		if x := a.next(); x.InvokeID != 5 || codeOf(t, x) != adscodec.CodeHostUnreachable {
			t.Errorf("%+v", x)
		}
		d.silent("a command left after its time")
		if g.count(server.ChangeUnknown) != 0 {
			t.Error("the first is not lost yet")
		}
		if err := g.StopForwarding(far.NetID); err != nil {
			t.Error(err)
		}
		a.silent("an answer that nobody knows")
		if g.count(server.ChangeUnknown) != 1 {
			t.Error(g.all())
		}
		write(6)
		if c := codeOf(t, a.next()); c != adscodec.CodeTargetMachineNotFound {
			t.Error(c)
		}
	})
}

var memoryWrite = func() []byte {
	b, _ := adscodec.WriteRequest{Group: adscodec.GroupMemory, Data: []byte{1, 0}}.Append(nil)
	return b
}()

// Samples can be faster than the answer that has their handle. A client that ended while the
// device was adding one leaves nothing there.
func TestForwardedSubscriptions(t *testing.T) {
	scripted(t, nil, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, func(t *testing.T, g gateway, conns chan rawProgram) {
		a := g.raw(t, source)
		a.send(to(adscodec.CmdAddNotification, 1, source), addX())
		d := <-conns
		f := d.next()
		sample := func(to ams.Addr, handles ...uint32) {
			var s []adscodec.Sample
			for _, h := range handles {
				s = append(s, adscodec.Sample{Handle: h, Time: time.Now(), Data: []byte{byte(h), 0}})
			}
			body, _ := adscodec.AppendNotification(nil, s)
			d.send(ams.Header{Source: far, Target: to, Command: adscodec.CmdNotification}, body)
		}
		number := func(f rawFrame) (h uint32) {
			n, err := adscodec.ParseNotification(f.data, false)
			if err != nil {
				t.Fatal(err)
			}
			for s := range n.Samples() {
				h = s.Handle
			}
			return h
		}
		// The value does not change after that, so the first sample is the only one.
		sample(f.Source, 0x55, 0x66)
		a.silent("a sample before the answer")
		d.ok(f, adscodec.AppendHandle(nil, 0x66))
		early, _ := adscodec.ParseHandle(a.next().data[4:])
		if n := number(a.next()); n != early {
			t.Error("the first sample has the handle", n, "after the answer with", early)
		}
		a.silent("one sample")
		sample(f.Source, 0x55, 0x66) // the first is of nothing that the client has
		if n := number(a.next()); n != early {
			t.Error(n)
		}
		d.send(ams.Header{Source: far, Target: f.Source, Command: adscodec.CmdNotification}, []byte{1, 2, 3})
		a.silent("a frame that cannot be read")
		a.send(to(adscodec.CmdDeleteNotification, 2, source), adscodec.AppendHandle(nil, early))
		x := d.next()
		if h, _ := adscodec.ParseHandle(x.data); h != 0x66 {
			t.Errorf("%#x", h)
		}
		d.ok(x, nil)
		a.next()
		sample(f.Source, 0x66)
		a.silent("a sample after the end")

		a.send(to(adscodec.CmdAddNotification, 3, source), addX())
		f = d.next()
		_ = a.Close()
		synctest.Wait()
		sample(f.Source, 0x77)
		d.ok(f, adscodec.AppendHandle(nil, 0x77))
		x = d.next()
		if h, _ := adscodec.ParseHandle(x.data); x.Command != adscodec.CmdDeleteNotification || h != 0x77 || x.Source != f.Source {
			t.Errorf("%+v", x)
		}
		d.ok(x, nil)
		d.silent("nothing is left")
	})
}

// Files belong to a client like symbols, and a search ends with its last file.
func TestForwardedFiles(t *testing.T) {
	scripted(t, nil, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, func(t *testing.T, g gateway, conns chan rawProgram) {
		sys := ams.Addr{NetID: far.NetID, Port: adscodec.PortSystemService}
		a, b := g.raw(t, source), g.raw(t, other)
		var d rawProgram
		ask := func(c rawProgram, as ams.Addr, group, offset uint32, data string) {
			x, _ := adscodec.ReadWriteRequest{Group: group, Offset: offset, ReadLength: 400, Data: []byte(data)}.Append(nil)
			c.send(ams.Header{Source: as, Target: sys, Command: adscodec.CmdReadWrite, InvokeID: 1}, x)
		}
		offset := func(f rawFrame) uint32 { r, _ := adscodec.ParseReadWriteRequest(f.data); return r.Offset }
		handle := func(c rawProgram, dev uint32, more string) uint32 {
			d.ok(d.next(), counted(append(adscodec.AppendHandle(nil, dev), more...)))
			f := c.next()
			if codeOf(t, f) != 0 {
				t.Fatal(codeOf(t, f))
			}
			h, _ := adscodec.ParseHandle(f.data[8:12])
			return h
		}
		ask(a, source, adscodec.GroupFileOpen, 1, "a.txt")
		d = <-conns
		file := handle(a, 3, "")
		for _, group := range []uint32{adscodec.GroupFileRead, adscodec.GroupFileWrite, adscodec.GroupFileClose, adscodec.GroupFileFind} {
			ask(b, other, group, file, "")
			if c := codeOf(t, b.next()); c != adscodec.CodeAccessDenied {
				t.Error("the file of another client:", c)
			}
		}
		ask(b, other, adscodec.GroupFileClose, 3, "") // the number at the device
		if c := codeOf(t, b.next()); c != adscodec.CodeNotFound {
			t.Error(c)
		}
		ask(a, source, adscodec.GroupFileFind, 1, "*")
		search := handle(a, 4, "first")
		ask(a, source, adscodec.GroupFileFind, search, "")
		if again := handle(a, 4, "second"); again != search {
			t.Error(again, search)
		}
		ask(a, source, adscodec.GroupFileFind, search, "")
		f := d.next()
		if offset(f) != 4 {
			t.Error(offset(f))
		}
		d.send(returned(f.Header, f.InvokeID), adscodec.AppendResult(nil, adscodec.CodeNotFound))
		a.next()
		// The end of the client closes the file, and not the search.
		_ = a.Close()
		f = d.next()
		if r, _ := adscodec.ParseReadWriteRequest(f.data); r.Group != adscodec.GroupFileClose || r.Offset != 3 {
			t.Errorf("%+v", r)
		}
		d.ok(f, counted(nil))
		d.silent("the search has ended")
	})
}

func handleAt(b []byte, at int) uint32 { return binary.LittleEndian.Uint32(b[at:]) }

// A sum with handles that are not those of the client: the device gets the other items, and
// the answer has all, each with its code. The client is told as by a device alone.
func TestForwardedSumInPart(t *testing.T) {
	const byHandle = adscodec.GroupValueByHandle
	scripted(t, nil, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, func(t *testing.T, g gateway, conns chan rawProgram) {
		a, b := g.raw(t, source), g.raw(t, other)
		a.send(to(adscodec.CmdAddNotification, 1, source), addX())
		d := <-conns
		d.ok(d.next(), adscodec.AppendHandle(nil, 0x55))
		sub, _ := adscodec.ParseHandle(a.next().data[4:])
		mine, _ := handleOf(t, a, d, source, 0xAA)
		yours, _ := handleOf(t, b, d, other, 0xBB)
		sum := func(group uint32, read int, data []byte) {
			x, _ := adscodec.ReadWriteRequest{Group: group, Offset: 3, ReadLength: uint32(read), Data: data}.Append(nil)
			a.send(to(adscodec.CmdReadWrite, 9, source), x)
		}
		reads := func(own uint32) []adscodec.ReadRequest {
			return []adscodec.ReadRequest{{Group: byHandle, Offset: yours, Length: 1}, {Group: byHandle, Offset: own, Length: 2}, {Group: byHandle, Offset: 12345, Length: 3}}
		}
		u32 := func(n ...uint32) (b []byte) {
			for _, n := range n {
				b = adscodec.AppendHandle(b, n)
			}
			return b
		}
		const denied, unknown, gone = uint32(adscodec.CodeAccessDenied), uint32(adscodec.CodeSymbolNotFound), uint32(adscodec.CodeInvalidNotifyHandle)
		write := func(own uint32, all bool) []byte {
			w := []adscodec.WriteRequest{{Group: byHandle, Offset: yours, Data: []byte{1}}, {Group: byHandle, Offset: own, Data: []byte{2, 3}}, {Group: byHandle, Offset: 12345, Data: []byte{4, 5, 6}}}
			if !all {
				w = w[1:2]
			}
			x, _ := adscodec.AppendSumWriteRequest(nil, w)
			return x
		}
		both := func(own uint32, all bool) []byte {
			w := []adscodec.ReadWriteRequest{{Group: byHandle, Offset: yours, ReadLength: 1, Data: []byte{1}}, {Group: byHandle, Offset: own, ReadLength: 2, Data: []byte{2, 3}}, {Group: byHandle, Offset: 12345, ReadLength: 3, Data: []byte{4, 5, 6}}}
			if !all {
				w = w[1:2]
			}
			x, _ := adscodec.AppendSumReadWriteRequest(nil, w)
			return x
		}
		add := func(own uint32, all bool) []byte {
			w := []adscodec.AddNotificationRequest{{Group: byHandle, Offset: yours, Length: 1}, {Group: byHandle, Offset: own, Length: 2}, {Group: byHandle, Offset: 12345, Length: 3}}
			if !all {
				w = w[1:2]
			}
			x, _ := adscodec.AppendSumAddNotificationRequest(nil, w)
			return x
		}
		read := func(own uint32, all bool) []byte {
			w := reads(own)
			if !all {
				w = w[1:2]
			}
			return adscodec.AppendSumReadRequest(nil, w)
		}
		for _, x := range []struct {
			group      uint32
			read, less int // the length of the answer, and that of the part for the device
			data       func(own uint32, all bool) []byte
			dev, want  []byte
		}{
			{adscodec.GroupSumRead, 18, 6, read, append(u32(0), 7, 8), append(u32(denied, 0, unknown), 0, 7, 8, 0, 0, 0)},
			// A device answers 0xF083 with the bytes that were asked for, or with those it announces.
			{adscodec.GroupSumReadEx, 30, 10, read, append(u32(0, 1), 7, 0), append(u32(denied, 1, 0, 1, unknown, 3), 0, 7, 0, 0, 0, 0)},
			{adscodec.GroupSumReadEx, 30, 10, read, append(u32(0, 1), 7), append(u32(denied, 0, 0, 1, unknown, 0), 7)},
			{adscodec.GroupSumReadEx2, 30, 10, read, append(u32(0, 1), 7), append(u32(denied, 0, 0, 1, unknown, 0), 7)},
			{adscodec.GroupSumWrite, 12, 4, write, u32(0x705), u32(denied, 0x705, unknown)},
			{adscodec.GroupSumReadWrite, 30, 10, both, append(u32(0, 2), 7, 8), append(u32(denied, 0, 0, 2, unknown, 0), 7, 8)},
			{adscodec.GroupSumAddNotification, 24, 8, add, u32(0x705, 0), u32(denied, 0, 0x705, 0, unknown, 0)},
		} {
			sum(x.group, x.read, x.data(mine, true))
			f := d.next()
			r, err := adscodec.ParseReadWriteRequest(f.data)
			if err != nil || r.Group != x.group || r.Offset != 1 || int(r.ReadLength) != x.less || !bytes.Equal(r.Data, x.data(0xAA, false)) {
				t.Errorf("%#x: the device got %+v, %v", x.group, r, err)
			}
			d.ok(f, counted(x.dev))
			if got := a.next(); got.InvokeID != 9 || !bytes.Equal(got.data, append(u32(0), counted(x.want)...)) {
				t.Errorf("%#x: %x, want %x", x.group, got.data, x.want)
			}
			// The sum as a whole failed at the device.
			sum(x.group, x.read, x.data(mine, true))
			f = d.next()
			d.ok(f, nil)
			a.silent("an answer that cannot be read")
			sum(x.group, x.read, x.data(mine, true))
			f = d.next()
			d.send(returned(f.Header, f.InvokeID), u32(0x701, 0))
			if c := codeOf(t, a.next()); c != adscodec.CodeServiceNotSupported {
				t.Error(c)
			}
			// No item is left, and nothing goes to the device.
			sum(x.group, x.read, x.data(yours, true))
			if got := a.next(); codeOf(t, got) != 0 || !bytes.Equal(got.data[8:12], u32(denied)) {
				t.Errorf("%#x: %x", x.group, got.data)
			}
			// The answer would not fit.
			sum(x.group, x.read-1, x.data(mine, true))
			if c := codeOf(t, a.next()); c != adscodec.CodeInvalidSize {
				t.Error(c)
			}
			d.silent("it got a part of a sum that was refused")
		}
		if n, c := g.count(server.ForwardRefused), g.Clients(); n < 6 || c[0].Handles != 1 || c[0].Subscriptions != 1 || c[1].Subscriptions != 0 {
			t.Error(n, c)
		}
		// The device announces more than there is.
		sum(adscodec.GroupSumReadWrite, 30, both(mine, true))
		d.ok(d.next(), counted(append(u32(0, 3), 7, 8)))
		a.silent("an answer that cannot be read")
		// Lengths that no answer has, and that are negative in 32 bits.
		sum(adscodec.GroupSumRead, 1000, adscodec.AppendSumReadRequest(nil, []adscodec.ReadRequest{{Group: byHandle, Offset: yours, Length: 1<<31 + 5}, {Group: byHandle, Offset: mine, Length: 1<<32 - 1}, {Group: byHandle, Offset: mine, Length: 1}}))
		if c := codeOf(t, a.next()); c != adscodec.CodeInvalidSize {
			t.Error(c)
		}
		sum(adscodec.GroupSumReadWrite, 30, both(mine, true))
		d.ok(d.next(), counted(append(u32(0, 1<<31+5), 7, 8)))
		a.silent("an answer that cannot be read")
		// A form that has no room for codes.
		x, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupSumRead, ReadLength: 6, Data: read(mine, true)}.Append(nil)
		a.send(to(adscodec.CmdReadWrite, 9, source), x)
		if c := codeOf(t, a.next()); c != adscodec.CodeAccessDenied {
			t.Error(c)
		}
		d.silent("a request that was refused")
		sum(adscodec.GroupSumReadWrite, 30, both(mine, true))
		d.ok(d.next(), counted([]byte{1, 2, 3}))
		a.silent("an answer that cannot be read")
		// A new handle next to a refused item has the number of the router too.
		mixed, _ := adscodec.AppendSumReadWriteRequest(nil, []adscodec.ReadWriteRequest{{Group: byHandle, Offset: yours, ReadLength: 1}, {Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("a\x00")}, {Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("b\x00")}})
		sum(adscodec.GroupSumReadWrite, 100, mixed)
		d.ok(d.next(), counted(append(u32(0, 4, 0, 4, 0xC0), 0xC1, 0, 0, 0)))
		made := a.next().data[8:]
		if first := handleAt(made, 24); !bytes.Equal(made, u32(denied, 0, 0, 4, 0, 4, first, first+1)) || first == 0xC0 {
			t.Errorf("%x", made)
		}
		if c := g.Clients(); c[0].Handles != 3 {
			t.Error(c)
		}
		// A device tells more than the handle to who has room for it, as ads-client does.
		x, _ = adscodec.ReadWriteRequest{Group: adscodec.GroupHandleByName, ReadLength: 0xFFFF, Data: []byte("a\x00")}.Append(nil)
		a.send(to(adscodec.CmdReadWrite, 9, source), x)
		d.ok(d.next(), counted(append(u32(0xC2, 4, 0), 'D', 'I', 'N', 'T')))
		if got := a.next().data[8:]; len(got) != 16 || handleAt(got, 0) != handleAt(made, 28)+1 || string(got[12:]) != "DINT" {
			t.Errorf("%x", got)
		}
		// Of subscriptions, only the own one ends.
		sum(adscodec.GroupSumDeleteNotification, 12, u32(yours, sub, 12345))
		f := d.next()
		if r, err := adscodec.ParseReadWriteRequest(f.data); err != nil || r.Offset != 1 || r.ReadLength != 4 || !bytes.Equal(r.Data, u32(0x55)) {
			t.Error(r, err)
		}
		d.ok(f, counted(u32(0)))
		if got := a.next(); !bytes.Equal(got.data[8:], u32(denied, 0, gone)) {
			t.Errorf("%x", got.data)
		}
		if c := g.Clients(); c[0].Subscriptions != 0 {
			t.Error(c)
		}
	})
}

// Sums that make and release handles.
func TestForwardedSums(t *testing.T) {
	scripted(t, nil, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, func(t *testing.T, g gateway, conns chan rawProgram) {
		a := g.raw(t, source)
		sum := func(group uint32, n int, data []byte) {
			x, _ := adscodec.ReadWriteRequest{Group: group, Offset: uint32(n), ReadLength: 1000, Data: data}.Append(nil)
			a.send(to(adscodec.CmdReadWrite, 1, source), x)
		}
		both := []adscodec.ReadWriteRequest{{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("a\x00")}, {Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("b\x00")}, {Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("c\x00")}}
		names, _ := adscodec.AppendSumReadWriteRequest(nil, both)
		sum(adscodec.GroupSumReadWrite, 3, names)
		d := <-conns
		var head, data []byte
		for i, code := range []adscodec.ReturnCode{0, adscodec.CodeSymbolNotFound, 0} {
			n := 0
			if code == 0 {
				n, data = 4, adscodec.AppendHandle(data, uint32(0xA0+i))
			}
			head = adscodec.AppendHandle(adscodec.AppendResult(head, code), uint32(n))
		}
		d.ok(d.next(), counted(append(head, data...)))
		results, err := adscodec.ParseSumReadWriteAnswer(a.next().data[8:], both)
		if err != nil || !errors.Is(results[1].Code, adscodec.CodeSymbolNotFound) {
			t.Fatal(results, err)
		}
		h0, _ := adscodec.ParseHandle(results[0].Data)
		h2, _ := adscodec.ParseHandle(results[2].Data)
		if c := g.Clients(); len(c) != 1 || c[0].Handles != 2 || c[0].Device != (ams.Addr{NetID: far.NetID}) {
			t.Errorf("%+v", c)
		}
		releases, _ := adscodec.AppendSumWriteRequest(nil, []adscodec.WriteRequest{{Group: adscodec.GroupReleaseHandle, Data: adscodec.AppendHandle(nil, h0)}, {Group: adscodec.GroupReleaseHandle, Data: adscodec.AppendHandle(nil, h2)}})
		sum(adscodec.GroupSumWrite, 2, releases)
		f := d.next()
		r, _ := adscodec.ParseReadWriteRequest(f.data)
		if w, err := adscodec.ParseSumWriteRequest(r.Data, 2); err != nil || w[0].Data[0] != 0xA0 || w[1].Data[0] != 0xA2 {
			t.Error(w, err)
		}
		d.ok(f, counted(adscodec.AppendResult(make([]byte, 4), adscodec.CodeDeviceError)))
		a.next()
		if c := g.Clients(); c[0].Handles != 1 {
			t.Errorf("%+v", c)
		}
		add, _ := adscodec.AppendSumAddNotificationRequest(nil, []adscodec.AddNotificationRequest{{Group: adscodec.GroupMemory, Length: 1}, {Group: adscodec.GroupMemory, Length: 1}})
		sum(adscodec.GroupSumAddNotification, 2, add)
		d.ok(d.next(), counted(adscodec.AppendSumHandles(nil, []adscodec.SumHandle{{Handle: 0x55}, {Code: adscodec.CodeNoMemory}})))
		subs, err := adscodec.ParseSumHandles(a.next().data[8:], 2)
		if err != nil || subs[1].Code != adscodec.CodeNoMemory || g.Clients()[0].Subscriptions != 1 {
			t.Error(subs, err)
		}
		sum(adscodec.GroupSumDeleteNotification, 1, adscodec.AppendHandle(nil, subs[0].Handle))
		f = d.next()
		if r, _ := adscodec.ParseReadWriteRequest(f.data); r.Data[0] != 0x55 {
			t.Error(r)
		}
		d.ok(f, counted(make([]byte, 4)))
		a.next()
		if c := g.Clients(); c[0].Subscriptions != 0 {
			t.Errorf("%+v", c)
		}
		// An answer that cannot be read has handles that nobody would know.
		sum(adscodec.GroupSumReadWrite, 3, names)
		d.ok(d.next(), counted([]byte{1, 2, 3}))
		a.silent("an answer that cannot be read")
		sum(adscodec.GroupSumRead, 0, adscodec.AppendSumReadRequest(nil, []adscodec.ReadRequest{{Group: adscodec.GroupMemory, Length: 1}}))
		d.ok(d.next(), counted([]byte{1})) // the form without codes
		if f := a.next(); len(f.data) != 9 {
			t.Error(f.data)
		}
		for _, x := range []struct {
			group uint32
			n     int
		}{{adscodec.GroupSumRead, 501}, {adscodec.GroupSumRead, 2}, {adscodec.GroupSumWrite, 2}, {adscodec.GroupSumReadWrite, 2}, {adscodec.GroupSumAddNotification, 2}, {adscodec.GroupSumDeleteNotification, 2}} {
			sum(x.group, x.n, []byte{1})
			if c := codeOf(t, a.next()); c != adscodec.CodeInvalidSize {
				t.Errorf("%#x: %v", x.group, c)
			}
		}
	})
}

// What the router cannot read, it does not send.
func TestForwardMalformed(t *testing.T) {
	scripted(t, nil, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, func(t *testing.T, g gateway, conns chan rawProgram) {
		a := g.raw(t, source)
		for cmd, want := range map[uint16]adscodec.ReturnCode{
			adscodec.CmdReadDeviceInfo: adscodec.CodeInvalidSize, adscodec.CmdReadState: adscodec.CodeInvalidSize, adscodec.CmdRead: adscodec.CodeInvalidSize, adscodec.CmdWrite: adscodec.CodeInvalidSize,
			adscodec.CmdReadWrite: adscodec.CodeInvalidSize, adscodec.CmdWriteControl: adscodec.CodeInvalidSize, adscodec.CmdAddNotification: adscodec.CodeInvalidSize, adscodec.CmdDeleteNotification: adscodec.CodeInvalidSize,
			99: adscodec.CodeServiceNotSupported,
		} {
			a.send(to(cmd, 1, source), []byte{1, 2, 3})
			if c := codeOf(t, a.next()); c != want {
				t.Errorf("command %d: %v", cmd, c)
			}
		}
		x, _ := adscodec.WriteRequest{Group: adscodec.GroupReleaseHandle, Data: []byte{1}}.Append(nil)
		a.send(to(adscodec.CmdWrite, 1, source), x)
		if c := codeOf(t, a.next()); c != adscodec.CodeAccessDenied {
			t.Error(c)
		}
		a.send(to(adscodec.CmdNotification, 1, source), []byte{1}) // a line for a log, which has no answer
		a.silent("an answer to a command without one")
		if len(conns) != 0 {
			t.Error("the router connected")
		}
	})
}

// A client that goes in the middle of a request is one that ended.
func TestForwardHalfRequest(t *testing.T) {
	scripted(t, nil, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, func(t *testing.T, g gateway, conns chan rawProgram) {
		c, err := g.ln.Dialer("192.0.2.20:50000")(t.Context(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		h := to(adscodec.CmdWrite, 1, source)
		h.StateFlags, h.Length = adscodec.FlagCommand, 100
		if _, err := c.Write(append([]byte{0, 0, 132, 0, 0, 0}, h.Append(nil)...)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait() // the router has the header, and waits for the rest
		_ = c.Close()
		if e := g.all(); len(e) != 2 || !strings.Contains(e[1].Reason, "EOF") || len(conns) != 0 || g.Stats().Memory != 0 || g.Stats().Requests != 1 {
			t.Error(g.all())
		}
	})
}

// A frame does not go back to where it came from, which ends a loop of two routers.
func TestForwardLoop(t *testing.T) {
	r := server.ForwardRule{Clients: []ams.NetID{clientID, far.NetID}, Ports: []uint16{far.Port}, Access: server.Full}
	opts := []server.Option{server.WithRoute(far.NetID, otherIP)}
	scripted(t, opts, server.Forwarding{Address: "192.0.2.20", Rules: []server.ForwardRule{r}}, func(t *testing.T, g gateway, conns chan rawProgram) {
		a := g.raw(t, source) // from the address of the rule
		a.send(to(adscodec.CmdReadState, 1, source), nil)
		if c := codeOf(t, a.next()); c != adscodec.CodeTargetMachineNotFound {
			t.Error(c)
		}
		b := g.raw(t, other)
		b.send(to(adscodec.CmdReadState, 1, far), nil) // with the NetID of the device
		if c := codeOf(t, b.next()); c != adscodec.CodeTargetMachineNotFound {
			t.Error(c)
		}
		if len(conns) != 0 {
			t.Error("the router connected")
		}
	})
}

// Limits hold for each client, and one that does not read loses only its own connection.
func TestForwardLimits(t *testing.T) {
	limits := server.Limits{Handles: 2, Subscriptions: 1, Clients: 8, Memory: 1 << 20, FrameData: 200 << 10}
	scripted(t, []server.Option{server.WithLimits(limits)}, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, func(t *testing.T, g gateway, conns chan rawProgram) {
		a := g.raw(t, source)
		a.send(to(adscodec.CmdReadState, 1, source), nil)
		d := <-conns
		d.ok(d.next(), []byte{5, 0, 0, 0})
		a.next()
		handleOf(t, a, d, source, 1)
		handleOf(t, a, d, source, 2)
		a.send(to(adscodec.CmdReadWrite, 1, source), byName())
		if c := codeOf(t, a.next()); c != adscodec.CodeNoMoreHandles {
			t.Error(c)
		}
		a.send(to(adscodec.CmdAddNotification, 1, source), addX())
		add := d.next() // one on its way counts
		a.send(to(adscodec.CmdAddNotification, 2, source), addX())
		if c := codeOf(t, a.next()); c != adscodec.CodeNoMoreHandles {
			t.Error(c)
		}
		d.send(returned(add.Header, add.InvokeID), adscodec.AppendResult(nil, adscodec.CodeNoMemory))
		a.next()
		// Two clients on a connection: the third takes the place of one that holds nothing.
		for port := uint16(1); port < 4; port++ {
			as := ams.Addr{NetID: clientID, Port: port}
			a.send(to(adscodec.CmdReadState, 1, as), nil)
			if f := d.next(); port < 3 {
				d.ok(f, []byte{5, 0, 0, 0})
				a.next()
			}
		}
		a.send(to(adscodec.CmdReadState, 1, ams.Addr{NetID: clientID, Port: 5}), nil)
		if c := codeOf(t, a.next()); c != adscodec.CodeNoMemory {
			t.Error(c)
		}

		slow, err := g.ln.Dialer("192.0.2.21:50000")(t.Context(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		s := transport.NewTCP(slow, 1<<20, time.Hour)
		for i := range uint32(8) {
			h := to(adscodec.CmdRead, i, other)
			h.StateFlags, h.Length = adscodec.FlagCommand, 12
			body := adscodec.ReadRequest{Group: adscodec.GroupMemory, Length: 100 << 10}.Append(nil)
			if _, err := s.Write(append(h.Append(nil), body...)); err != nil {
				t.Fatal(err)
			}
			d.ok(d.next(), counted(make([]byte, 100<<10)))
			synctest.Wait()
			if g.Stats().Connections == 1 {
				break
			}
		}
		if g.Stats().Connections != 1 {
			t.Error("the slow client is still there")
		}
		a.send(to(adscodec.CmdReadState, 1, source), nil)
		d.ok(d.next(), []byte{5, 0, 0, 0})
		if c := codeOf(t, a.next()); c != adscodec.CodeOK {
			t.Error(c)
		}
	})
}

// A client without a rule gets for every command what it gets for a NetID that nobody
// has, and the device hears nothing.
func TestForwardWithoutRuleIsNobody(t *testing.T) {
	onlyOther := server.ForwardRule{Clients: []ams.NetID{otherID}, Ports: []uint16{far.Port}, Access: server.Full}
	scripted(t, nil, server.Forwarding{Rules: []server.ForwardRule{onlyOther}}, func(t *testing.T, g gateway, conns chan rawProgram) {
		a := g.raw(t, source)
		nowhere := ams.Addr{NetID: ams.NetID{203, 0, 113, 9, 1, 1}, Port: far.Port}
		answer := func(target ams.Addr, cmd uint16) string {
			a.send(ams.Header{Source: source, Target: target, Command: cmd, InvokeID: 5}, []byte{1, 2, 3})
			synctest.Wait()
			select {
			case f, ok := <-a.frames:
				if !ok {
					t.Fatal("the connection has ended")
				}
				return fmt.Sprintf("command %d, flags %#x, code %#x, %d bytes, invoke ID %d, from port %d", f.Command, f.StateFlags, f.ErrorCode, len(f.data), f.InvokeID, f.Source.Port)
			default:
				return "no answer"
			}
		}
		for cmd := uint16(0); cmd <= 10; cmd++ {
			if nobody, got := answer(nowhere, cmd), answer(far, cmd); got != nobody || got == "no answer" {
				t.Errorf("command %d: %s, and for a NetID that nobody has: %s", cmd, got, nobody)
			}
		}
		if n := g.count(server.ForwardRefused); n != 11 {
			t.Error(n, "events")
		}
		// With a rule, a notification that is refused has no answer: it is no request.
		b := g.raw(t, other)
		b.send(ams.Header{Source: other, Target: ams.Addr{NetID: far.NetID, Port: 852}, Command: adscodec.CmdNotification, InvokeID: 5}, nil)
		b.send(ams.Header{Source: other, Target: ams.Addr{NetID: far.NetID, Port: 852}, Command: adscodec.CmdReadState, InvokeID: 6}, nil)
		if f := b.next(); f.InvokeID != 6 || adscodec.ReturnCode(f.ErrorCode) != adscodec.CodeTargetPortNotFound {
			t.Errorf("%+v", f)
		}
		if len(conns) != 0 {
			t.Error("the device was asked")
		}
	})
}

// The numbers of handles go on when a forwarding is stopped and made again: a number of
// before is no handle of anything.
func TestForwardedHandleNumbersGoOn(t *testing.T) {
	ln := new(pipe.Listener)
	f := server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}
	f.Dial = func(ctx context.Context, n, a string) (net.Conn, error) {
		return ln.Dialer("192.0.2.10:40000")(ctx, n, a)
	}
	forwarded(t, nil, f, func(t *testing.T, g gateway) {
		*ln = *pipe.Listen(farIP + ":48898")
		d, err := server.New(far, server.WithRoute(gatewayID, netip.MustParseAddr("192.0.2.10")))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"Main.x", "Main.y"} {
			if err := d.AddSymbol(server.Symbol{Name: name, Type: "INT", Writable: true, Data: []byte{7, 0}}); err != nil {
				t.Fatal(err)
			}
		}
		served := make(chan error, 1)
		go func() { served <- d.Serve(ln) }()
		defer func() { _ = d.Close(); <-served; <-d.Done() }()
		a := g.raw(t, source)
		byName := func(name string) uint32 {
			data, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte(name + "\x00")}.Append(nil)
			code, r := a.ask(source, far, adscodec.CmdReadWrite, 1, data)
			if code != adscodec.CodeOK {
				t.Fatal(code)
			}
			return binary.LittleEndian.Uint32(r[4:])
		}
		write := func(handle uint32) adscodec.ReturnCode {
			w, _ := adscodec.WriteRequest{Group: adscodec.GroupValueByHandle, Offset: handle, Data: []byte{9, 9}}.Append(nil)
			code, _ := a.ask(source, far, adscodec.CmdWrite, 3, w)
			return code
		}
		x := byName("Main.x")
		if err := g.StopForwarding(far.NetID); err != nil {
			t.Fatal(err)
		}
		again := f
		again.Target, again.Source, again.Address = far.NetID, gatewayID, farIP
		if err := g.Forward(again); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		y := byName("Main.y")
		if y == x {
			t.Errorf("the number %d was given twice", x)
		}
		if code := write(x); code != adscodec.CodeSymbolNotFound {
			t.Error("a write with the handle of before:", code)
		}
		if code := write(y); code != adscodec.CodeOK {
			t.Error("a write with the new handle:", code)
		}
		if x, _ := d.Value("Main.x"); !bytes.Equal(x, []byte{7, 0}) {
			t.Errorf("Main.x is % X", x)
		}
	})
}

// A device that does not answer keeps the clients of others from nothing, and what it
// forgot is forgotten after a while.
func TestForwardUnanswered(t *testing.T) {
	scripted(t, nil, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, func(t *testing.T, g gateway, conns chan rawProgram) {
		a := g.raw(t, source)
		state := func() { a.send(to(adscodec.CmdReadState, 1, source), nil) }
		state()
		d := <-conns
		d.next()
		for range 255 {
			state()
			d.next()
		}
		state()
		if c := codeOf(t, a.next()); c != adscodec.CodeBusy {
			t.Error(c)
		}
		b := g.raw(t, other)
		b.send(to(adscodec.CmdReadState, 1, other), nil)
		d.ok(d.next(), []byte{5, 0, 0, 0})
		b.next()
		time.Sleep(2 * time.Minute)
		state()
		d.ok(d.next(), []byte{5, 0, 0, 0})
		if c := codeOf(t, a.next()); c != adscodec.CodeOK {
			t.Error(c)
		}
	})
}

// A device that sends what is no AMS frame loses the connection, and so does one whose TLS
// fails. An answer without room for it is not given.
func TestForwardBrokenDevice(t *testing.T) {
	scripted(t, []server.Option{server.WithLimits(server.Limits{Memory: 4096})}, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, func(t *testing.T, g gateway, conns chan rawProgram) {
		a := g.raw(t, source)
		big, _ := adscodec.WriteRequest{Group: adscodec.GroupMemory, Data: make([]byte, 5000)}.Append(nil)
		a.send(to(adscodec.CmdWrite, 1, source), big)
		if c := codeOf(t, a.next()); c != adscodec.CodeNoMemory {
			t.Error(c)
		}
		a.send(to(adscodec.CmdWrite, 1, source), slices.Clone(memoryWrite))
		d := <-conns
		d.ok(d.next(), make([]byte, 5000))
		a.silent("an answer that is too large")
		if g.count(server.ChangeUnknown) != 1 {
			t.Error(g.all())
		}
		a.send(to(adscodec.CmdAddNotification, 1, source), addX())
		f := d.next()
		d.ok(f, adscodec.AppendHandle(nil, 0x55))
		a.next()
		body, _ := adscodec.AppendNotification(nil, []adscodec.Sample{{Handle: 0x55, Time: time.Now()}}) // the device ends it
		d.send(ams.Header{Source: far, Target: f.Source, Command: adscodec.CmdNotification}, body)
		a.next()
		if c := g.Clients(); c[0].Subscriptions != 0 {
			t.Errorf("%+v", c)
		}
		if err := d.WriteControl(0x4711, make([]byte, 32)); err != nil {
			t.Error(err)
		}
		if g.count(server.DeviceLost) != 1 || g.Stats().Malformed != 1 {
			t.Error(g.all())
		}
	})
	cert, ca := testcert.New(t, nil, bubble), testcert.New(t, nil, bubble)
	f := server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}, TLS: &secure.Client{Certificate: cert.Certificate, Fingerprints: []secure.Fingerprint{ca.Fingerprint()}}}
	atDevice(t, f, nil, func(t *testing.T, g gateway, _ *server.Server) {
		c := g.dial(t, source)
		defer shut(t, c)
		if _, err := c.Device(far).State(t.Context()); !errors.Is(err, adscodec.CodeHostUnreachable) {
			t.Error(err)
		}
	})
}

// The connection to the device can have TLS, and the one of the client on its own.
func TestForwardSecure(t *testing.T) {
	cert, ca := testcert.New(t, nil, bubble), testcert.New(t, nil, bubble)
	peer := secure.Server{Certificate: ca.Certificate, NetID: routerID, Peers: []secure.Peer{{NetID: gatewayID, Fingerprints: []secure.Fingerprint{cert.Fingerprint()}}}}
	f := server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}, TLS: &secure.Client{Certificate: cert.Certificate, Fingerprints: []secure.Fingerprint{ca.Fingerprint()}}}
	atDevice(t, f, []server.Option{server.WithTLS(peer)}, func(t *testing.T, g gateway, _ *server.Server) {
		c := g.dial(t, source)
		defer shut(t, c)
		if _, err := c.Device(far).State(t.Context()); err != nil {
			t.Error(err)
		}
		if !has(g.all(), server.DeviceConnected, ams.Addr{NetID: routerID}) {
			t.Error(g.all())
		}
	})
}

// A request about files whose form nobody describes can have the handle of another client,
// so the device does not get it, whatever the command and also in a sum. At another port the
// same index group is that of the application.
func TestForwardUndescribedFiles(t *testing.T) {
	var asked atomic.Int32
	authorizer := server.WithAuthorizer(func(context.Context, server.AccessRequest) error { asked.Add(1); return nil })
	atDeviceWith(t, []server.Option{authorizer}, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, nil, func(t *testing.T, g gateway, _ *server.Server) {
		ctx := t.Context()
		c := g.dial(t, source)
		defer shut(t, c)
		sys, plc := c.Device(ams.Addr{NetID: far.NetID, Port: adscodec.PortSystemService}), c.Device(far)
		ways := func(d *client.Device, group uint32) map[string]error {
			items, err := d.SumRead(ctx, []adscodec.ReadRequest{{Group: adscodec.GroupHostName, Length: 4}, {Group: group, Offset: 1, Length: 4}})
			if err == nil {
				err = items[1].Err()
			}
			return map[string]error{
				"Read":      second2(d.Read(ctx, group, 1, 4)),
				"Write":     d.Write(ctx, group, 1, []byte{1}),
				"ReadWrite": second2(d.ReadWrite(ctx, group, 1, 4, []byte{1})),
				"subscribe": second2(d.Subscribe(ctx, client.SubscribeRequest{Group: group, Offset: 1, Length: 4}, func(client.Sample) {})),
				"a sum":     err,
			}
		}
		refused := 0
		for group := uint32(98); group <= 142; group++ {
			undescribed := group >= 100 && group <= 102 || group >= 124 && group <= 130 || group >= 135 && group <= 139
			before := asked.Load()
			for how, err := range ways(sys, group) {
				if err == nil || errors.Is(err, adscodec.CodeAccessDenied) != undescribed {
					t.Errorf("%d, %s: %v", group, how, err)
				}
				if undescribed {
					refused++
				}
			}
			if n := asked.Load() - before; (n == 0) != undescribed {
				t.Errorf("%d: the authorizer was asked %d times", group, n)
			}
		}
		for how, err := range ways(plc, 124) {
			if err == nil || errors.Is(err, adscodec.CodeAccessDenied) {
				t.Errorf("at another port, %s: %v", how, err)
			}
		}
		if refused != 15*5 {
			t.Error(refused, "requests were to be refused")
		}
		told := 0
		for _, e := range g.all() {
			if e.Kind == server.ForwardRefused && e.Code == adscodec.CodeAccessDenied && strings.Contains(e.Reason, "files") {
				told++
			}
		}
		if told == 0 {
			t.Error("no event says why")
		}
	})
}
