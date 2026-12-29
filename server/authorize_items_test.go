package server_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// requests returns what was asked since the last call.
func (a *asked) requests() []server.AccessRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.all
	a.all = nil
	return out
}

func codes(res []adscodec.SumResult) (out []adscodec.ReturnCode) {
	for _, r := range res {
		out = append(out, r.Code)
	}
	return out
}

const ok, denied = adscodec.CodeOK, adscodec.CodeAccessDenied

// The authorizer is asked about every item of a sum, with the class that the item has
// when it is sent alone. An item that it refuses has the code in its place and no effect,
// and the others are carried out.
func TestAuthorizerSumItems(t *testing.T) {
	a := new(asked)
	withPump(t, []server.Option{server.WithAuthorizer(a.authorize)}, func(t *testing.T, b *bench, d *client.Device, types *client.Types) {
		ctx := t.Context()
		var handled []string
		must(t, b.ServeRoutes(server.RouteService{
			Add:    func(context.Context, adscodec.RouteEntry) error { handled = append(handled, "add route"); return nil },
			Remove: func(context.Context, string) error { handled = append(handled, "remove route"); return nil },
		}))
		must(t, b.HandleMethod("Main.pump", "Stop", func(context.Context, server.Call) (server.Result, error) {
			handled = append(handled, "method")
			return server.Result{}, nil
		}))
		entry, err := adscodec.RouteEntry{Name: "x", Address: "192.0.2.9", NetID: clientID}.Append(nil)
		must(t, err)
		name, err := adscodec.AppendRouteName(nil, "x")
		must(t, err)
		raw, err := d.ReadWrite(ctx, adscodec.GroupHandleByName, 0, 4, []byte("Main.pump#Stop\x00"))
		must(t, err)
		method := binary.LittleEndian.Uint32(raw)
		a.requests()

		writes := []adscodec.WriteRequest{
			{Group: server.SymbolGroup, Offset: 2, Data: []byte{9, 9}},
			{Group: adscodec.GroupAddRoute, Data: entry},
			{Group: adscodec.GroupRemoveRoute, Data: name},
		}
		both := []adscodec.ReadWriteRequest{
			{Group: adscodec.GroupAddRoute, Data: entry},
			{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("Main.ro\x00")},
			{Group: adscodec.GroupValueByHandle, Offset: method},
			{Group: adscodec.GroupValueByName, ReadLength: 2, Data: []byte("Main.ro\x00")},
		}
		// Alone, each is what it is in a sum.
		var alone []server.Operation
		for _, w := range writes {
			must(t, d.Write(ctx, w.Group, w.Offset, w.Data))
		}
		for _, r := range both {
			_, _ = d.ReadWrite(ctx, r.Group, r.Offset, int(r.ReadLength), r.Data) // a route is added with a Write: the service refuses this one
		}
		for _, q := range a.requests() {
			if q.Sum != 0 {
				t.Errorf("%+v", q)
			}
			alone = append(alone, q.Operation)
		}
		if want := []server.Operation{server.OperationWrite, server.OperationRoute, server.OperationRoute, server.OperationRoute, server.OperationRead, server.OperationMethod, server.OperationRead}; !slices.Equal(alone, want) {
			t.Fatal(alone)
		}
		must(t, b.SetValue("Main.rw", []byte{5, 0}))
		handled = nil
		a.set(func(_ context.Context, q server.AccessRequest) error {
			if q.Operation == server.OperationRoute || q.Operation == server.OperationMethod {
				return errors.New("policy: no")
			}
			return nil
		})
		before := b.Stats()
		res, err := d.SumWrite(ctx, writes)
		if got := codes(res); err != nil || !slices.Equal(got, []adscodec.ReturnCode{ok, denied, denied}) {
			t.Error(got, err)
		}
		res, err = d.SumReadWrite(ctx, both)
		if got := codes(res); err != nil || !slices.Equal(got, []adscodec.ReturnCode{denied, ok, denied, ok}) || !slices.Equal(res[3].Data, []byte{1, 0}) {
			t.Error(got, err)
		}
		if v, _ := b.Value("Main.rw"); len(handled) != 0 || !slices.Equal(v, []byte{9, 9}) {
			t.Errorf("handled %v, value %v", handled, v)
		}
		got := a.requests()
		if len(got) != len(alone) {
			t.Fatalf("asked %d times", len(got))
		}
		for i, q := range got {
			sum, command, group, length := uint32(adscodec.GroupSumWrite), uint16(adscodec.CmdWrite), uint32(0), 0
			if i < len(writes) {
				group, length = writes[i].Group, 12+len(writes[i].Data)
			} else {
				r := both[i-len(writes)]
				sum, command, group, length = adscodec.GroupSumReadWrite, adscodec.CmdReadWrite, r.Group, 16+len(r.Data)
			}
			if q.Operation != alone[i] || q.Sum != sum || q.Command != command || q.Group != group || q.Length != length || q.Forwarded || q.ConnID != 1 || q.Target != plc {
				t.Errorf("item %d: %+v", i, q)
			}
		}
		synctest.Wait() // for what follows the answer
		if s := b.Stats(); s.Unauthorized-before.Unauthorized != 4 || s.AuthorizerFailed != 0 || s.Authorizers != 0 {
			t.Errorf("%+v", s)
		}
		var groups []uint32
		for _, e := range b.refusals() {
			groups = append(groups, e.Group)
		}
		if !slices.Equal(groups, []uint32{adscodec.GroupAddRoute, adscodec.GroupRemoveRoute, adscodec.GroupAddRoute, adscodec.GroupValueByHandle}) {
			t.Errorf("events for %#x", groups)
		}

		// Notifications that a sum adds and ends.
		a.set(func(_ context.Context, q server.AccessRequest) error {
			if q.Operation == server.OperationSubscribe && q.Offset == 2 {
				return adscodec.CodeInvalidAccess
			}
			return nil
		})
		item := func(offset uint32) client.SubscribeItem {
			return client.SubscribeItem{SubscribeRequest: client.SubscribeRequest{Group: server.SymbolGroup, Offset: offset, Length: 2}, Handler: func(client.Sample) {}}
		}
		subs, err := d.SumSubscribe(ctx, []client.SubscribeItem{item(0), item(2), item(0)})
		must(t, err)
		if subs[0].Err != nil || !errors.Is(subs[1].Err, adscodec.CodeInvalidAccess) || subs[2].Err != nil || b.Clients()[0].Subscriptions != 2 {
			t.Errorf("%+v, %+v", subs, b.Clients())
		}
		for _, q := range a.requests() {
			if q.Operation != server.OperationSubscribe || q.Sum != adscodec.GroupSumAddNotification || q.Command != adscodec.CmdAddNotification || q.Group != server.SymbolGroup {
				t.Errorf("%+v", q)
			}
		}
		n := 0
		a.set(func(_ context.Context, q server.AccessRequest) error {
			if n++; n == 1 {
				return errors.New("policy: no")
			}
			return nil
		})
		res, err = d.SumUnsubscribe(ctx, []*client.Subscription{subs[0].Subscription, subs[2].Subscription})
		if got := codes(res); err != nil || !slices.Equal(got, []adscodec.ReturnCode{denied, ok}) || b.Clients()[0].Subscriptions != 1 {
			t.Error(got, err, b.Clients())
		}
		for _, q := range a.requests() {
			if q.Operation != server.OperationSubscribe || q.Sum != adscodec.GroupSumDeleteNotification || q.Command != adscodec.CmdDeleteNotification {
				t.Errorf("%+v", q)
			}
		}

		// A sum that cannot be read, or has more items than a sum may have, is refused
		// without a question, and so is a request that is too short.
		a.set(nil)
		a.requests()
		_, err = d.ReadWrite(ctx, adscodec.GroupSumWrite, 3, 12, []byte{1, 2, 3})
		code(t, "a sum that cannot be read", err, adscodec.CodeInvalidSize)
		_, err = d.ReadWrite(ctx, adscodec.GroupSumRead, 501, 4*501, make([]byte, 12*501))
		code(t, "a sum of too many items", err, adscodec.CodeInvalidSize)
		short := rawDial(t, b)
		must(t, short.send(adscodec.CmdReadWrite, adscodec.FlagCommand, []byte{1, 2, 3}))
		if got := short.code(); got == adscodec.CodeOK || len(a.requests()) != 0 {
			t.Errorf("%v, and the authorizer was asked", got)
		}

		// A sum of reads without return codes cannot say which item was refused: nothing of
		// it is answered.
		reads := []adscodec.ReadRequest{{Group: server.SymbolGroup, Offset: 0, Length: 2}, {Group: server.SymbolGroup, Offset: 2, Length: 2}}
		data := adscodec.AppendSumReadRequest(nil, reads)
		a.set(func(_ context.Context, q server.AccessRequest) error {
			if q.Offset == 2 {
				return errors.New("policy: no")
			}
			return nil
		})
		_, err = d.ReadWrite(ctx, adscodec.GroupSumRead, 0, 4, data)
		code(t, "without return codes", err, denied)
		if got := a.requests(); len(got) != 2 || got[0].Command != adscodec.CmdRead || got[1].Sum != adscodec.GroupSumRead {
			t.Errorf("%+v", got)
		}
		with, err := d.SumRead(ctx, reads)
		if got := codes(with); err != nil || !slices.Equal(got, []adscodec.ReturnCode{ok, denied}) || !slices.Equal(with[0].Data, []byte{1, 0}) {
			t.Error(with, err)
		}
		a.set(nil)
		if v, err := d.ReadWrite(ctx, adscodec.GroupSumRead, 0, 4, data); err != nil || !slices.Equal(v, []byte{1, 0, 9, 9}) {
			t.Error(v, err)
		}
	})
}

// The items of one sum are decided in order in one place among the decisions, and within
// the time of one request. An item whose decision fails is refused, and so is every item
// that has no decision when the time is over.
func TestAuthorizerSumItemsFail(t *testing.T) {
	a := new(asked)
	run(t, []server.Option{server.WithAuthorizer(a.authorize), server.WithAuthorizerTimeout(2 * time.Second), server.WithLimits(server.Limits{Handlers: 1})}, func(t *testing.T, b *bench) {
		d, ctx := dial(t, b, client.WithRequestTimeout(time.Minute)), t.Context()
		// Items of different lengths tell the authorizer which one it is asked about.
		var writes []adscodec.WriteRequest
		for i := range 4 {
			writes = append(writes, adscodec.WriteRequest{Group: server.SymbolGroup, Offset: 8, Data: make([]byte, i+1)})
		}
		sum := func() []adscodec.ReturnCode {
			t.Helper()
			res, err := d.SumWrite(ctx, writes)
			must(t, err)
			return codes(res)
		}
		places := 0
		a.set(func(_ context.Context, q server.AccessRequest) error {
			places = max(places, b.Stats().Authorizers)
			if q.Length == 12+2 {
				panic("policy")
			}
			return nil
		})
		if got := sum(); !slices.Equal(got, []adscodec.ReturnCode{ok, denied, ok, ok}) || places != 1 {
			t.Error(got, places)
		}
		a.set(func(_ context.Context, q server.AccessRequest) error {
			if q.Length == 12+3 {
				runtime.Goexit()
			}
			return nil
		})
		if got := sum(); !slices.Equal(got, []adscodec.ReturnCode{ok, ok, denied, denied}) {
			t.Error(got)
		}
		a.requests()
		start := time.Now()
		a.set(func(ctx context.Context, q server.AccessRequest) error {
			if q.Length == 12+2 {
				<-ctx.Done()
			}
			return nil
		})
		if got := sum(); !slices.Equal(got, []adscodec.ReturnCode{ok, denied, denied, denied}) || time.Since(start) != 2*time.Second {
			t.Error(got, time.Since(start))
		}
		if got := a.requests(); len(got) != 2 {
			t.Errorf("asked %d times", len(got))
		}
		synctest.Wait() // the authorizer that was late gives its place back
		s := b.Stats()
		if s.Unauthorized != 6 || s.AuthorizerFailed != 6 || s.Panics != 2 || s.Authorizers != 0 {
			t.Errorf("%+v", s)
		}
		a.set(nil)
	})
}

// A router asks about each item of a sum that it passes on. The device does not get an
// item that was refused, and the client has the code of the refusal for it.
func TestAuthorizerSumItemsForwarded(t *testing.T) {
	a := new(asked)
	atDeviceWith(t, []server.Option{server.WithAuthorizer(a.authorize)}, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, nil, func(t *testing.T, g gateway, d *server.Server) {
		ctx := t.Context()
		c := g.dial(t, source)
		defer shut(t, c)
		dev := c.Device(far)
		if _, err := dev.State(ctx); err != nil {
			t.Fatal(err)
		}
		a.requests()
		a.set(func(_ context.Context, q server.AccessRequest) error {
			if q.Operation == server.OperationWrite && q.Offset == 2 {
				return adscodec.CodeInvalidAccess
			}
			return nil
		})
		writes := []adscodec.WriteRequest{{Group: server.SymbolGroup, Offset: 0, Data: []byte{8, 0}}, {Group: server.SymbolGroup, Offset: 2, Data: []byte{8, 0}}}
		res, err := dev.SumWrite(ctx, writes)
		if got := codes(res); err != nil || !slices.Equal(got, []adscodec.ReturnCode{ok, adscodec.CodeInvalidAccess}) {
			t.Error(got, err)
		}
		x, _ := d.Value("Main.x")
		y, _ := d.Value("Main.y")
		if x[0] != 8 || y[0] != 7 {
			t.Error("the device has", x, y)
		}
		got := a.requests()
		if len(got) != 2 {
			t.Fatalf("%+v", got)
		}
		for i, q := range got {
			if q.Operation != server.OperationWrite || !q.Forwarded || q.Sum != adscodec.GroupSumWrite || q.Command != adscodec.CmdWrite || q.Group != server.SymbolGroup || q.Offset != writes[i].Offset || q.Length != 14 || q.Target != far {
				t.Errorf("item %d: %+v", i, q)
			}
		}
		// A read of an index group that the router does not know may do anything at the
		// device: it is a write, alone and in a sum.
		a.set(nil)
		_, _ = dev.Read(ctx, 0x9999, 0, 1)
		_, _ = dev.SumRead(ctx, []adscodec.ReadRequest{{Group: 0x9999, Length: 1}, {Group: server.SymbolGroup, Length: 2}})
		if got := a.classes(); !slices.Equal(got, []string{"write", "write", "read"}) {
			t.Error(got)
		}
		// All refused: the device gets nothing, and the answer has a code for each.
		a.set(func(_ context.Context, q server.AccessRequest) error {
			if q.Sum != 0 {
				return errors.New("policy: no")
			}
			return nil
		})
		res, err = dev.SumWrite(ctx, []adscodec.WriteRequest{{Group: server.SymbolGroup, Offset: 0, Data: []byte{7, 0}}, {Group: server.SymbolGroup, Offset: 2, Data: []byte{7, 0}}})
		if got := codes(res); err != nil || !slices.Equal(got, []adscodec.ReturnCode{denied, denied}) {
			t.Error(got, err)
		}
		// Without return codes nothing of the sum is passed on.
		reads := adscodec.AppendSumReadRequest(nil, []adscodec.ReadRequest{{Group: server.SymbolGroup, Offset: 0, Length: 2}, {Group: server.SymbolGroup, Offset: 2, Length: 2}})
		a.set(func(_ context.Context, q server.AccessRequest) error {
			if q.Sum != 0 && q.Offset == 2 {
				return errors.New("policy: no")
			}
			return nil
		})
		before := d.Stats().Requests
		_, err = dev.ReadWrite(ctx, adscodec.GroupSumRead, 0, 4, reads)
		code(t, "without return codes", err, denied)
		if x, _ := d.Value("Main.x"); x[0] != 8 || d.Stats().Requests != before {
			t.Errorf("the device has %v, after %d requests", x, d.Stats().Requests-before)
		}
		synctest.Wait() // for what follows the answer
		if n := g.Stats().Unauthorized; n != 4 || g.count(server.ForwardRefused) != 0 {
			t.Errorf("%d refused, %v", n, g.all())
		}
		a.set(nil)
		if v, err := dev.ReadWrite(ctx, adscodec.GroupSumRead, 0, 4, reads); err != nil || !slices.Equal(v, []byte{8, 0, 7, 0}) {
			t.Error(v, err)
		}
	})
}

// The frames for a program on the machine of the router are passed on as they are: a sum
// with an item that is refused is refused as a whole.
func TestAuthorizerSumItemsProgram(t *testing.T) {
	a := new(asked)
	withLocal(t, []server.Option{server.WithAuthorizer(a.authorize)}, func(t *testing.T, r localRouter) {
		reg := r.serve(t, device(t, helper, 7))
		defer func() { _ = reg.Close() }()
		remote := r.client(t)
		defer shut(t, remote)
		ctx, d := t.Context(), remote.Device(helper)
		a.set(func(_ context.Context, q server.AccessRequest) error {
			if q.Operation == server.OperationWrite {
				return errors.New("no")
			}
			return nil
		})
		reads := []adscodec.ReadRequest{{Group: server.SymbolGroup, Offset: 0, Length: 2}}
		if res, err := d.SumRead(ctx, reads); err != nil || res[0].Data[0] != 7 {
			t.Error(res, err)
		}
		a.requests()
		_, err := d.SumReadWrite(ctx, []adscodec.ReadWriteRequest{
			{Group: adscodec.GroupValueByName, ReadLength: 2, Data: []byte("Main.x\x00")},
			{Group: 0x4040, Data: []byte{1}},
		})
		code(t, "a sum for a program", err, denied)
		got := a.requests()
		if len(got) != 2 || got[0].Operation != server.OperationRead || got[1].Operation != server.OperationWrite || got[1].Sum != adscodec.GroupSumReadWrite || got[1].Group != 0x4040 || got[1].Length != 17 {
			t.Errorf("%+v", got)
		}
		a.set(nil)
	})
}

// Of the 32 places for decisions, one source address has 8 and one connection 4. Who has
// more requests than that waits for a place of its own share, in the order of coming and
// at most as long as a decision may take, and takes none from another address: that one
// is answered at once.
func TestAuthorizerPlaces(t *testing.T) {
	a := new(asked)
	opts := []server.Option{server.WithAuthorizer(a.authorize), server.WithRoute(otherID, otherIP), server.WithAuthorizerTimeout(2 * time.Second)}
	run(t, opts, func(t *testing.T, b *bench) {
		ctx := t.Context()
		release := make(chan struct{})
		a.set(func(_ context.Context, q server.AccessRequest) error {
			if q.Remote.Addr() == clientIP {
				<-release // it does not look at its context
			}
			return nil
		})
		const many = 40
		failed := make(chan error, many)
		var slow []*client.Device
		for range many {
			d := dial(t, b, client.WithRequestTimeout(time.Minute))
			slow = append(slow, d)
			go func() { failed <- d.Write(ctx, server.SymbolGroup, 2, []byte{9, 9}) }()
		}
		synctest.Wait()
		if s := b.Stats(); s.Authorizers != 8 || s.AuthorizerWaited != many-8 || s.AuthorizerBusy != 0 || b.DecisionAddresses() != 1 {
			t.Errorf("%+v, %d addresses", s, b.DecisionAddresses())
		}
		c, err := client.Dial(ctx, "plc", client.WithLocalAddr(ams.Addr{NetID: otherID, Port: 30000}), client.WithDialer(b.ln.Dialer(otherIP.String()+":5000")))
		must(t, err)
		defer shut(t, c)
		other, start := c.Device(plc), time.Now()
		for range 200 {
			must(t, other.Write(ctx, server.SymbolGroup, 2, []byte{7, 7}))
		}
		synctest.Wait() // for what follows the answer
		if s := b.Stats(); time.Since(start) != 0 || s.Authorizers != 8 || s.AuthorizerBusy != 0 || s.Unauthorized != 0 {
			t.Errorf("after %v: %+v", time.Since(start), s)
		}
		// The time of a decision ends: the 8 that were asked are refused, and so are the
		// 32 that waited, which were not asked. The 8 keep their places.
		for range many {
			code(t, "slow", <-failed, denied)
		}
		synctest.Wait() // for what follows the answer
		if s := b.Stats(); time.Since(start) != 2*time.Second || s.Authorizers != 8 || s.AuthorizerBusy != many-8 || s.AuthorizerFailed != many || len(a.requests()) != 8+200 {
			t.Errorf("after %v: %+v", time.Since(start), s)
		}
		must(t, other.Write(ctx, server.SymbolGroup, 2, []byte{7, 7}))
		close(release)
		synctest.Wait()
		if s := b.Stats(); s.Authorizers != 0 || b.DecisionAddresses() != 0 {
			t.Errorf("%+v, %d addresses", s, b.DecisionAddresses())
		}

		// One connection whose decisions do not return has 4 places at most.
		release = make(chan struct{})
		for i := range 5 {
			start := time.Now()
			code(t, "late", slow[0].Write(ctx, server.SymbolGroup, 2, []byte{9, 9}), denied)
			if waited := time.Since(start); i < 4 && waited != 2*time.Second || i == 4 && waited != 0 {
				t.Errorf("request %d waited %v", i, waited)
			}
		}
		synctest.Wait() // for what follows the answer
		if s := b.Stats(); s.Authorizers != 4 || s.AuthorizerBusy != many-8+1 {
			t.Errorf("%+v", s)
		}
		must(t, other.Write(ctx, server.SymbolGroup, 2, []byte{7, 7}))
		close(release)
		synctest.Wait()
		if v, _ := b.Value("Main.rw"); !slices.Equal(v, []byte{7, 7}) || b.Stats().Authorizers != 0 || b.DecisionAddresses() != 0 {
			t.Errorf("%v, %+v", v, b.Stats())
		}
		a.set(nil)
	})
}

// A request whose address has a place, when the server has none, waits for one: it is
// asked as soon as a place is free, or refused when the time of a decision is over.
func TestAuthorizerPlacesOfServer(t *testing.T) {
	a := new(asked)
	opts := []server.Option{server.WithAuthorizer(a.authorize), server.InsecureAllowAnyClient(), server.WithAuthorizerTimeout(2 * time.Second), server.WithLimits(server.Limits{Handlers: 8})}
	run(t, opts, func(t *testing.T, b *bench) {
		ctx := t.Context()
		release := make(chan struct{})
		a.set(func(_ context.Context, q server.AccessRequest) error {
			if q.Length == 12+2 {
				<-release
			}
			return nil
		})
		from := func(address int) *client.Device {
			c, err := client.Dial(ctx, "plc", client.WithRequestTimeout(time.Minute), client.WithDialer(b.ln.Dialer(fmt.Sprintf("192.0.2.%d:5000", 100+address))))
			must(t, err)
			t.Cleanup(func() { _ = c.Close(); <-c.Done() })
			return c.Device(plc)
		}
		// Four addresses take their two places each: all eight of the server.
		failed := make(chan error, 8)
		for address := range 4 {
			for range 2 {
				d := from(address)
				go func() { failed <- d.Write(ctx, server.SymbolGroup, 2, []byte{9, 9}) }()
			}
		}
		synctest.Wait()
		if s := b.Stats(); s.Authorizers != 8 || s.AuthorizerWaited != 0 || b.DecisionAddresses() != 4 {
			t.Fatalf("%+v, %d addresses", s, b.DecisionAddresses())
		}
		// A fifth address waits, and is refused after the time of a decision, with the eight.
		late, start := from(4), time.Now()
		code(t, "no place of the server", late.Write(ctx, server.SymbolGroup, 2, []byte{1}), denied)
		synctest.Wait() // for what follows the answer
		if s := b.Stats(); time.Since(start) != 2*time.Second || s.AuthorizerWaited != 1 || s.AuthorizerBusy != 1 || s.Authorizers != 8 {
			t.Errorf("after %v: %+v", time.Since(start), s)
		}
		for range 8 {
			code(t, "slow", <-failed, denied)
		}
		// The next one waits until a place is free, and is carried out then.
		done := make(chan error, 1)
		go func() { done <- late.Write(ctx, server.SymbolGroup, 2, []byte{1}) }()
		synctest.Wait()
		if s := b.Stats(); s.AuthorizerWaited != 2 || len(done) != 0 {
			t.Errorf("%+v", s)
		}
		close(release)
		must(t, <-done)
		synctest.Wait()
		if s := b.Stats(); s.Authorizers != 0 || s.AuthorizerBusy != 1 || b.DecisionAddresses() != 0 {
			t.Errorf("%+v, %d addresses", s, b.DecisionAddresses())
		}
		a.set(nil)
	})
}
