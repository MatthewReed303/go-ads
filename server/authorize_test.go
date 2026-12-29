// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

// asked is an authorizer that keeps what it was asked, and answers with decide.
type asked struct {
	mu     sync.Mutex
	all    []server.AccessRequest
	decide func(context.Context, server.AccessRequest) error
}

func (a *asked) authorize(ctx context.Context, r server.AccessRequest) error {
	a.mu.Lock()
	a.all = append(a.all, r)
	decide := a.decide
	a.mu.Unlock()
	if decide == nil {
		return nil
	}
	return decide(ctx, r)
}

func (a *asked) set(decide func(context.Context, server.AccessRequest) error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.decide = decide
}

// classes returns the operations that were asked about since the last call.
func (a *asked) classes() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, r := range a.all {
		out = append(out, r.Operation.String())
	}
	a.all = nil
	return out
}

func refuseAll(context.Context, server.AccessRequest) error { return errors.New("policy: no") }

// refusals returns the events of refused requests.
func (b *bench) refusals() (out []server.Event) {
	synctest.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range b.events {
		if e.Kind == server.RequestRefused {
			out = append(out, e)
		}
	}
	return out
}

// Every request that a client can send to a device is asked about once, with its class, before
// anything happens. When the authorizer refuses all of them, nothing has an effect.
func TestAuthorizerSweep(t *testing.T) {
	a := new(asked)
	withPump(t, []server.Option{server.WithAuthorizer(a.authorize)}, func(t *testing.T, b *bench, d *client.Device, types *client.Types) {
		ctx := t.Context()
		var handled []string
		note := func(what string) server.Handler {
			return func(context.Context, server.Request) ([]byte, error) {
				handled = append(handled, what)
				return []byte{1}, nil
			}
		}
		const group = 0x4040
		must(t, b.HandleRead(group, note("read")), b.HandleChange(group, note("change")))
		b.HandleControl(note("control"))
		must(t, b.HandleMethod("Main.pump", "Stop", func(context.Context, server.Call) (server.Result, error) {
			handled = append(handled, "method")
			return server.Result{}, nil
		}))
		must(t, b.ServeRoutes(server.RouteService{
			List: func(context.Context) ([]adscodec.RouteEntry, error) {
				handled = append(handled, "routes")
				return nil, nil
			},
			Add:    func(context.Context, adscodec.RouteEntry) error { handled = append(handled, "add route"); return nil },
			Remove: func(context.Context, string) error { handled = append(handled, "remove route"); return nil },
		}))
		must(t, b.ServeLog(server.LogService{Receive: func(context.Context, server.LogLine) { handled = append(handled, "log") }}))
		// What is prepared while everything is allowed.
		handle, err := d.OpenHandle(ctx, "Main.rw")
		must(t, err)
		method, err := d.OpenMethod(ctx, types, "Main.pump", "Stop", undetected)
		must(t, err)
		sub, err := d.Subscribe(ctx, client.SubscribeRequest{Group: server.SymbolGroup, Offset: 2, Length: 2}, func(client.Sample) {})
		must(t, err)
		a.classes()

		requests := []struct {
			name  string
			class string
			do    func() error
		}{
			{"info", "read", func() error { _, err := d.Info(ctx); return err }},
			{"state", "read", func() error { _, err := d.State(ctx); return err }},
			{"read", "read", func() error { _, err := d.Read(ctx, server.SymbolGroup, 0, 2); return err }},
			{"read by a handler", "read", func() error { _, err := d.Read(ctx, group, 0, 1); return err }},
			{"read by name", "read", func() error { _, err := d.ReadByName(ctx, "Main.ro", 2); return err }},
			{"read by handle", "read", func() error { _, err := handle.Read(ctx); return err }},
			{"symbols", "read", func() error { _, err := d.Read(ctx, adscodec.GroupSymbolUpload, 0, 4096); return err }},
			{"handle by name", "read", func() error { _, err := d.OpenHandle(ctx, "Main.ro"); return err }},
			{"sum of reads", "read", func() error {
				res, err := d.SumRead(ctx, []adscodec.ReadRequest{{Group: server.SymbolGroup, Offset: 0, Length: 2}})
				return item(res, err)
			}},
			{"sum of names", "read", func() error {
				res, err := d.SumOpen(ctx, []string{"Main.ro"})
				return errors.Join(err, res[0].Err)
			}},
			{"routes", "read", func() error { _, err := d.Routes(ctx); return err }},
			{"write", "write", func() error { return d.Write(ctx, server.SymbolGroup, 2, []byte{9, 9}) }},
			{"write by a handler", "write", func() error { return d.Write(ctx, group, 0, []byte{1}) }},
			{"write by handle", "write", func() error { return handle.Write(ctx, []byte{9, 9}) }},
			{"read and write by a handler", "write", func() error { _, err := d.ReadWrite(ctx, group, 0, 1, []byte{1}); return err }},
			{"sum of writes", "write", func() error {
				res, err := d.SumWrite(ctx, []adscodec.WriteRequest{{Group: server.SymbolGroup, Offset: 2, Data: []byte{9, 9}}})
				return item(res, err)
			}},
			{"sum of reads and writes", "write", func() error {
				res, err := d.SumReadWrite(ctx, []adscodec.ReadWriteRequest{{Group: group, Data: []byte{1}, ReadLength: 1}})
				return item(res, err)
			}},
			{"control", "control", func() error { return d.WriteControl(ctx, adscodec.StateStop, 0, nil) }},
			{"subscribe", "subscribe", func() error {
				_, err := d.Subscribe(ctx, client.SubscribeRequest{Group: server.SymbolGroup, Length: 2}, func(client.Sample) {})
				return err
			}},
			{"sum of subscriptions", "subscribe", func() error {
				res, err := d.SumSubscribe(ctx, []client.SubscribeItem{{SubscribeRequest: client.SubscribeRequest{Group: server.SymbolGroup, Length: 2}, Handler: func(client.Sample) {}}})
				return errors.Join(err, res[0].Err)
			}},
			{"method", "method", func() error { _, err := method.Call(ctx, nil); return err }},
			{"add a route", "route", func() error {
				return d.AddRoute(ctx, adscodec.RouteEntry{Name: "x", Address: "192.0.2.9", NetID: clientID})
			}},
			{"remove a route", "route", func() error { return d.RemoveRoute(ctx, "x") }},
		}
		line, err := adscodec.LogLine{Text: "x", Time: time.Unix(1, 0)}.Append(nil)
		must(t, err)
		program := rawDial(t, b)
		requests = append(requests, struct {
			name  string
			class string
			do    func() error
		}{"line for the log", "write", func() error {
			err := program.send(adscodec.CmdNotification, adscodec.FlagCommand, line)
			synctest.Wait() // the protocol has no answer to a line
			return errors.Join(err, adscodec.CodeAccessDenied)
		}})
		// Allowed, each is asked about with its class. What a client reads around it is a read.
		for _, r := range requests {
			if err := r.do(); err != nil && r.name != "line for the log" {
				t.Errorf("%s, allowed: %v", r.name, err)
			}
			got := a.classes()
			if !slices.Contains(got, r.class) || slices.ContainsFunc(got, func(c string) bool { return c != r.class && c != "read" }) {
				t.Errorf("%s: asked as %v, want %s", r.name, got, r.class)
			}
		}
		if !slices.Contains(handled, "log") || !slices.Contains(handled, "method") || !slices.Contains(handled, "add route") || !slices.Contains(handled, "control") {
			t.Fatalf("handlers: %v", handled)
		}
		// With its class refused, none has an effect.
		must(t, b.SetValue("Main.rw", []byte{5, 0}))
		was := b.Clients()
		before := b.Stats()
		handled = nil
		for _, r := range requests {
			a.set(func(_ context.Context, q server.AccessRequest) error {
				if q.Operation.String() == r.class {
					return errors.New("policy: no")
				}
				return nil
			})
			if err := r.do(); !errors.Is(err, adscodec.CodeAccessDenied) {
				t.Errorf("%s, refused: %v", r.name, err)
			}
			if got := a.classes(); got[len(got)-1] != r.class {
				t.Errorf("%s: asked as %v, want %s", r.name, got, r.class)
			}
		}
		a.set(refuseAll)
		code(t, "the end of a subscription", sub.Unsubscribe(ctx), adscodec.CodeAccessDenied)
		if got := a.classes(); !slices.Equal(got, []string{"subscribe"}) {
			t.Error(got)
		}
		if v, _ := b.Value("Main.rw"); len(handled) != 0 || !slices.Equal(v, []byte{5, 0}) || b.State().ADS != adscodec.StateRun {
			t.Errorf("an effect: %v, %v", handled, v)
		}
		synctest.Wait() // for what follows the answer
		after := b.Stats()
		if n := uint64(len(requests) + 1); after.Unauthorized-before.Unauthorized != n || after.AuthorizerFailed != 0 || after.Authorizers != 0 || after.Handlers != 0 {
			t.Errorf("%+v", after)
		}
		if c := b.Clients(); !slices.Equal(c[:1], was[:1]) && (c[0].Handles != was[0].Handles || c[0].Subscriptions != was[0].Subscriptions) {
			t.Errorf("clients: %+v, were %+v", c, was)
		}
		events := b.refusals()
		if len(events) != len(requests)+1 {
			t.Fatalf("%d events", len(events))
		}
		for _, e := range events {
			if e.Cause != server.CauseAuthorizer || e.Reason != "policy: no" || e.Code != adscodec.CodeAccessDenied || e.ConnID < 1 || e.ConnID > 2 || e.Source.NetID != clientID || e.Target != plc ||
				e.Identity != server.IdentityClaimed || e.Operation == 0 || e.Command == 0 {
				t.Errorf("%+v", e)
			}
		}
		a.set(nil) // the client ends what it has
	})
}

// item is the error of a sum, or that of its first item: a sum is decided item by item.
func item(res []adscodec.SumResult, err error) error {
	if err != nil {
		return err
	}
	return res[0].Err()
}

func must(t *testing.T, errs ...error) {
	t.Helper()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// The files of a device are a class of their own.
func TestAuthorizerFiles(t *testing.T) {
	a := new(asked)
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		if _, err := f.client().List(t.Context(), "*"); err != nil {
			t.Fatal(err)
		}
		if got := a.classes(); len(got) == 0 || slices.ContainsFunc(got, func(c string) bool { return c != "file" }) {
			t.Error(got)
		}
		// By the commands that no file service uses too, and a handle is released as read.
		a.set(nil)
		_, _ = f.Read(t.Context(), adscodec.GroupFileRead, 1, 4)
		_ = f.Write(t.Context(), adscodec.GroupFileClose, 1, nil)
		_ = f.Write(t.Context(), adscodec.GroupReleaseHandle, 0, []byte{1, 0, 0, 0})
		if got := a.classes(); !slices.Equal(got[len(got)-3:], []string{"file", "file", "read"}) {
			t.Error(got)
		}
		a.set(refuseAll)
		_, err := f.client().List(t.Context(), "*")
		code(t, "refused", err, adscodec.CodeAccessDenied)
		if b.FileOwners() != 0 {
			t.Error("a listing was begun")
		}
	}, server.WithAuthorizer(a.authorize))
}

// What the authorizer gets says how the client is known, and what was asked for.
func TestAuthorizerRequest(t *testing.T) {
	a := new(asked)
	withTLS(t, false, []server.Option{server.WithAuthorizer(a.authorize)}, func(t *testing.T, b *bench, s secure.Client) {
		c, err := secured(t, b, client.WithTLS(s))
		must(t, err)
		must(t, c.Device(plc).Write(t.Context(), server.SymbolGroup, 2, []byte{1, 2}))
		a.mu.Lock()
		defer a.mu.Unlock()
		q := a.all[len(a.all)-1]
		want := server.AccessRequest{Operation: server.OperationWrite, ConnID: 1, Remote: q.Remote, Identity: server.IdentityVerified, Secure: q.Secure,
			Source: q.Source, Target: plc, InvokeID: q.InvokeID, Command: adscodec.CmdWrite, Group: server.SymbolGroup, Offset: 2, Length: 14}
		if q != want || q.Source.NetID != clientID || q.Remote.Addr() != clientIP || q.Secure.Router != clientID || q.Secure.Fingerprint != secure.FingerprintOf(s.Certificate.Leaf) {
			t.Errorf("%+v", q)
		}
	})
}

// The error of a refusal can choose the code of the answer. It never chooses success.
func TestAuthorizerCode(t *testing.T) {
	a := new(asked)
	run(t, []server.Option{server.WithAuthorizer(a.authorize)}, func(t *testing.T, b *bench) {
		d := dial(t, b)
		for _, x := range []struct {
			err  error
			want adscodec.ReturnCode
		}{
			{fmt.Errorf("protected: %w", adscodec.CodeInvalidAccess), adscodec.CodeInvalidAccess},
			{adscodec.CodeOK, adscodec.CodeAccessDenied},
			{errors.New("no"), adscodec.CodeAccessDenied},
		} {
			a.set(func(context.Context, server.AccessRequest) error { return x.err })
			err := d.Write(t.Context(), server.SymbolGroup, 2, []byte{9, 9})
			code(t, fmt.Sprint(x.err), err, x.want)
		}
		if v, _ := b.Value("Main.rw"); !slices.Equal(v, []byte{0, 0}) {
			t.Error(v)
		}
		a.set(nil)
	})
}

// An authorizer that fails refuses: a panic, the end of its goroutine, and a decision that
// comes too late. The connection goes on, and nothing of the request happens.
func TestAuthorizerFails(t *testing.T) {
	a := new(asked)
	var log logged
	defer func() {
		records, text := log.records(t)
		if with(records, "ads server: authorizer failed", map[string]any{"level": "WARN", "cause": "authorizer failed", "conn": 1, "remote": "192.0.2.20:5000"}) == nil ||
			with(records, "ads server: callback panicked", map[string]any{"callback": "authorizer"}) == nil || strings.Contains(text, "policy") {
			t.Error(text)
		}
	}()
	run(t, []server.Option{server.WithLogger(log.logger()), server.WithAuthorizer(a.authorize), server.WithAuthorizerTimeout(2 * time.Second), server.WithLimits(server.Limits{Handlers: 16})}, func(t *testing.T, b *bench) {
		release := make(chan struct{})
		d, ctx := dial(t, b, client.WithRequestTimeout(time.Minute)), t.Context()
		write := func() error { return d.Write(ctx, server.SymbolGroup, 2, []byte{9, 9}) }
		for _, x := range []struct {
			name   string
			decide func(context.Context, server.AccessRequest) error
		}{
			{"panic", func(context.Context, server.AccessRequest) error { panic("policy") }},
			{"goexit", func(context.Context, server.AccessRequest) error { runtime.Goexit(); return nil }},
			{"cancelled", func(ctx context.Context, _ server.AccessRequest) error { <-ctx.Done(); return nil }},
			// They ignore their context, and allow when it is too late.
			{"late", func(context.Context, server.AccessRequest) error { <-release; return nil }},
			{"late too", func(context.Context, server.AccessRequest) error { <-release; return nil }},
		} {
			name := x.name
			a.set(x.decide)
			start := time.Now()
			code(t, name, write(), adscodec.CodeAccessDenied)
			if waited := time.Since(start); waited > 2*time.Second {
				t.Errorf("%s: waited %v", name, waited)
			}
		}
		// The connection has its share of the places, an eighth, with the two that did not
		// return: nobody is asked, and the request does not wait.
		a.classes()
		start := time.Now()
		code(t, "no place", write(), adscodec.CodeAccessDenied)
		if time.Since(start) != 0 {
			t.Error("it waited")
		}
		synctest.Wait()
		s := b.Stats()
		if got := a.classes(); len(got) != 0 || s.Authorizers != 2 || s.Unauthorized != 6 || s.AuthorizerFailed != 6 || s.AuthorizerBusy != 1 || s.AuthorizerWaited != 0 || s.Panics != 2 {
			t.Errorf("%v, %+v", got, s)
		}
		var reasons []string
		for _, e := range b.refusals() {
			if e.Cause != server.CauseAuthorizerFailed {
				t.Errorf("%+v", e)
			}
			reasons = append(reasons, e.Reason)
		}
		slices.Sort(reasons)
		if want := []string{server.ErrDecisionFailed.Error(), server.ErrDecisionFailed.Error(), server.ErrDecisionTimedOut.Error(), server.ErrDecisionTimedOut.Error(), server.ErrDecisionTimedOut.Error(), server.ErrDecisionBusy.Error()}; !slices.Equal(reasons, want) {
			t.Error(reasons)
		}
		// What comes late changes nothing, and gives the places back.
		close(release)
		synctest.Wait()
		if v, _ := b.Value("Main.rw"); !slices.Equal(v, []byte{0, 0}) || b.Stats().Authorizers != 0 {
			t.Errorf("%v, %+v", v, b.Stats())
		}
		a.set(nil)
		if err := write(); err != nil {
			t.Error(err)
		}
	})
}

// Close does not wait for an authorizer, and a decision that comes after it is dropped. Done
// waits for it.
func TestAuthorizerAndClose(t *testing.T) {
	a := new(asked)
	run(t, []server.Option{server.WithAuthorizer(a.authorize)}, func(t *testing.T, b *bench) {
		d := dial(t, b)
		release := make(chan struct{})
		a.set(func(context.Context, server.AccessRequest) error { <-release; return nil })
		failed := make(chan error, 1)
		go func() { failed <- d.Write(t.Context(), server.SymbolGroup, 2, []byte{9, 9}) }()
		synctest.Wait()
		if b.Stats().Authorizers != 1 {
			t.Fatal("not asked")
		}
		must(t, b.Close())
		if err := <-failed; !errors.Is(err, client.ErrOutcomeUnknown) {
			t.Error(err)
		}
		synctest.Wait()
		select {
		case <-b.Done():
			t.Error("done while the authorizer runs")
		default:
		}
		close(release)
		<-b.Done()
		if v, _ := b.Value("Main.rw"); !slices.Equal(v, []byte{0, 0}) {
			t.Error(v)
		}
	})
}

// What the server refuses for everybody is not asked about, and the authorizer cannot
// allow what the server refuses.
func TestAuthorizerOnlyRestricts(t *testing.T) {
	a := new(asked)
	run(t, []server.Option{server.WithAuthorizer(a.authorize)}, func(t *testing.T, b *bench) {
		r := rawDial(t, b)
		must(t, r.send(adscodec.CmdRead, adscodec.FlagCommand, []byte{1, 2, 3})) // too short
		if c := r.code(); c != adscodec.CodeInvalidSize {
			t.Error(c)
		}
		must(t, r.send(77, adscodec.FlagCommand, nil))
		if c := r.code(); c != adscodec.CodeServiceNotSupported {
			t.Error(c)
		}
		if got := a.classes(); len(got) != 0 {
			t.Error(got)
		}
		d := dial(t, b)
		err := d.Write(t.Context(), server.SymbolGroup, 0, []byte{1, 2}) // Main.ro
		if err == nil || errors.Is(err, adscodec.CodeAccessDenied) {
			t.Error(err)
		}
		if got := a.classes(); !slices.Equal(got, []string{"write"}) {
			t.Error(got)
		}
	})
}

// A router asks before it passes a request on: to a device on another machine, and to a
// program of its own. It classes the request by what it can read of it.
func TestAuthorizerForwarded(t *testing.T) {
	a := new(asked)
	atDeviceWith(t, []server.Option{server.WithAuthorizer(a.authorize)}, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, nil, func(t *testing.T, g gateway, d *server.Server) {
		ctx := t.Context()
		c := g.dial(t, source)
		defer shut(t, c)
		dev := c.Device(far)
		if _, err := dev.State(ctx); err != nil {
			t.Fatal(err)
		}
		h, err := dev.Open(ctx, "Main.x")
		must(t, err)
		sub, err := h.Subscribe(ctx, client.SubscribeRequest{Length: 2}, func(client.Sample) {})
		must(t, err)
		must(t, h.Write(ctx, []byte{8, 0}))
		_ = dev.WriteControl(ctx, adscodec.StateStop, 0, nil) // the device has no handler for it
		_, _ = c.SystemService(far.NetID).Files().List(ctx, "*")
		_ = c.Device(ams.Addr{NetID: far.NetID, Port: adscodec.PortSystemService}).RemoveRoute(ctx, "x")
		got := a.classes()
		for _, class := range []string{"read", "subscribe", "write", "control", "file", "route"} {
			if !slices.Contains(got, class) {
				t.Errorf("no %s in %v", class, got)
			}
		}
		a.mu.Lock()
		a.decide = func(_ context.Context, q server.AccessRequest) error {
			if !q.Forwarded || q.Target.NetID != far.NetID || q.Identity != server.IdentityClaimed {
				t.Errorf("%+v", q)
			}
			if q.Operation != server.OperationRead {
				return adscodec.CodeInvalidAccess
			}
			return nil
		}
		a.mu.Unlock()
		code(t, "write", h.Write(ctx, []byte{9, 0}), adscodec.CodeInvalidAccess)
		code(t, "unsubscribe", sub.Unsubscribe(ctx), adscodec.CodeInvalidAccess)
		if v, err := h.Read(ctx); err != nil || v[0] != 8 {
			t.Error(v, err)
		}
		if v, _ := d.Value("Main.x"); v[0] != 8 {
			t.Error("the device has", v)
		}
		refused := 0
		for _, e := range g.all() {
			if e.Kind == server.RequestRefused && e.Target.NetID == far.NetID && e.Code == adscodec.CodeInvalidAccess {
				refused++
			}
			if e.Kind == server.ForwardRefused {
				t.Errorf("%+v", e)
			}
		}
		synctest.Wait() // for what follows the answer
		if refused != 2 || g.Stats().Unauthorized != 2 {
			t.Errorf("%d events, %+v", refused, g.Stats())
		}
		a.set(nil)
	})
}

func TestAuthorizerPrograms(t *testing.T) {
	a := new(asked)
	withLocal(t, []server.Option{server.WithAuthorizer(a.authorize)}, func(t *testing.T, r localRouter) {
		reg := r.serve(t, device(t, helper, 7))
		defer func() { _ = reg.Close() }()
		local, remote := r.register(t, 0), r.client(t)
		defer shut(t, local)
		defer shut(t, remote)
		ctx := t.Context()
		a.set(func(_ context.Context, q server.AccessRequest) error {
			if q.Operation == server.OperationWrite {
				return errors.New("no")
			}
			return nil
		})
		for name, c := range map[string]*client.Client{"a program": local, "a client": remote} {
			d := c.Device(helper)
			if v, err := d.ReadByName(ctx, "Main.x", 2); err != nil || v[0] != 7 {
				t.Error(name, v, err)
			}
			code(t, name, d.Write(ctx, server.SymbolGroup, 0, []byte{9, 0}), adscodec.CodeAccessDenied)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		kinds := map[server.Identity]int{}
		for _, q := range a.all {
			if q.Target == helper {
				kinds[q.Identity]++
				if !q.Forwarded {
					t.Errorf("%+v", q)
				}
			}
		}
		if kinds[server.IdentityLocal] != 2 || kinds[server.IdentityClaimed] != 2 {
			t.Error(kinds)
		}
		a.decide = nil
	})
}

func TestAuthorizerNames(t *testing.T) {
	for v, want := range map[fmt.Stringer]string{
		server.OperationRoute: "route", server.Operation(0): "Operation(0)", server.Operation(9): "Operation(9)",
		server.IdentityLocal: "local", server.Identity(0): "Identity(0)", server.Identity(9): "Identity(9)",
		server.CauseApplication: "application", server.Cause(-1): "Cause(-1)", server.Cause(99): "Cause(99)",
	} {
		if v.String() != want {
			t.Errorf("%q, want %q", v, want)
		}
	}
	if _, err := server.New(plc, server.WithAuthorizerTimeout(-1)); err == nil {
		t.Error("a negative time")
	}
}

// A route change is asked as one where this server carries it out, at any AMS port, and
// for a system service that it passes a request on to. At another port of a device on
// another machine, or of a program, the index groups mean what that one makes of them,
// which the router cannot know: a change there is asked as a write.
func TestAuthorizerRouteChangePassedOn(t *testing.T) {
	a := new(asked)
	last := func(t *testing.T, what string, want server.Operation, forwarded bool) {
		t.Helper()
		a.mu.Lock()
		defer a.mu.Unlock()
		if len(a.all) == 0 {
			t.Fatalf("%s: nothing was asked", what)
		}
		if q := a.all[len(a.all)-1]; q.Operation != want || q.Forwarded != forwarded || q.Group != adscodec.GroupRemoveRoute {
			t.Errorf("%s: asked as %v, forwarded %t, group %d; want %v, %t", what, q.Operation, q.Forwarded, q.Group, want, forwarded)
		}
		a.all = nil
	}
	atDeviceWith(t, []server.Option{server.WithAuthorizer(a.authorize)}, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, nil, func(t *testing.T, g gateway, d *server.Server) {
		ctx := t.Context()
		c := g.dial(t, source)
		defer shut(t, c)
		_ = c.Device(ams.Addr{NetID: far.NetID, Port: adscodec.PortSystemService}).RemoveRoute(ctx, "x")
		last(t, "the system service of a device on another machine", server.OperationRoute, true)
		_ = c.Device(far).RemoveRoute(ctx, "x")
		last(t, "another port of that device", server.OperationWrite, true)
		// Who refuses route changes only lets that write pass, and the device decides.
		a.set(func(_ context.Context, q server.AccessRequest) error {
			if q.Operation == server.OperationRoute {
				return errors.New("no")
			}
			return nil
		})
		code(t, "the system service", c.Device(ams.Addr{NetID: far.NetID, Port: adscodec.PortSystemService}).RemoveRoute(ctx, "x"), adscodec.CodeAccessDenied)
		if err := c.Device(far).RemoveRoute(ctx, "x"); errors.Is(err, adscodec.CodeAccessDenied) || err == nil {
			t.Errorf("another port: %v, want the answer of the device, which has no such group", err)
		}
		a.set(nil)
	})
	withLocal(t, []server.Option{server.WithAuthorizer(a.authorize)}, func(t *testing.T, r localRouter) {
		ctx := t.Context()
		// A device of this server carries a route change out itself, at a port that is not
		// that of the system service too.
		removed := 0
		reg := r.serve(t, device(t, helper, 7))
		defer func() { _ = reg.Close() }()
		own := device(t, ams.Addr{NetID: plc.NetID, Port: 852}, 1)
		must(t, own.ServeRoutes(server.RouteService{Remove: func(context.Context, string) error { removed++; return nil }}))
		join(t, r.routed, own)
		c := r.client(t)
		defer shut(t, c)
		a.classes()
		must(t, c.Device(ams.Addr{NetID: plc.NetID, Port: 852}).RemoveRoute(ctx, "x"))
		last(t, "a device of this server at port 852", server.OperationRoute, false)
		_ = c.Device(helper).RemoveRoute(ctx, "x")
		last(t, "a program", server.OperationWrite, true)
		a.set(func(_ context.Context, q server.AccessRequest) error {
			if q.Operation == server.OperationRoute {
				return errors.New("no")
			}
			return nil
		})
		code(t, "a device of this server", c.Device(ams.Addr{NetID: plc.NetID, Port: 852}).RemoveRoute(ctx, "x"), adscodec.CodeAccessDenied)
		if removed != 1 {
			t.Errorf("%d routes removed, want the one that was allowed", removed)
		}
		a.set(nil)
	})
}

// A program on the machine of the router that asks a device on another machine is asked
// about as a client is: the rules of Forward first, then the authorizer, and what is
// refused does not reach the device.
func TestAuthorizerForwardedFromProgram(t *testing.T) {
	a := new(asked)
	rules := []server.ForwardRule{{Clients: []ams.NetID{gatewayID}, Ports: []uint16{far.Port}, Access: server.Full}}
	atDeviceWith(t, []server.Option{server.WithAuthorizer(a.authorize)}, server.Forwarding{Rules: rules}, nil, func(t *testing.T, g gateway, d *server.Server) {
		ctx := t.Context()
		local := pipe.Listen("127.0.0.1:48898")
		served := make(chan error, 1)
		go func() { served <- g.ServeLocal(local, gatewayID) }()
		defer func() {
			_ = local.Close()
			<-served
		}()
		p, err := client.Dial(ctx, "127.0.0.1", client.WithRegistration(0), client.WithDialer(local.Dialer("127.0.0.1:50000")))
		must(t, err)
		defer shut(t, p)
		dev := p.Device(far)
		must(t, dev.Write(ctx, server.SymbolGroup, 0, []byte{8, 0}))
		a.mu.Lock()
		if len(a.all) != 1 || !a.all[0].Forwarded || a.all[0].Identity != server.IdentityLocal || a.all[0].Operation != server.OperationWrite || a.all[0].Target != far {
			t.Errorf("asked: %+v", a.all)
		}
		a.all = nil
		a.mu.Unlock()
		a.set(refuseAll)
		code(t, "a write", dev.Write(ctx, server.SymbolGroup, 0, []byte{9, 0}), adscodec.CodeAccessDenied)
		if _, err := dev.Read(ctx, server.SymbolGroup, 0, 2); !errors.Is(err, adscodec.CodeAccessDenied) {
			t.Errorf("a read: %v", err)
		}
		res, err := dev.SumRead(ctx, []adscodec.ReadRequest{{Group: server.SymbolGroup, Length: 2}})
		code(t, "an item of a sum", item(res, err), adscodec.CodeAccessDenied)
		if v, _ := d.Value("Main.x"); v[0] != 8 {
			t.Error("the device has", v)
		}
		if got := a.classes(); len(got) != 3 {
			t.Errorf("asked %v, want each request once", got)
		}
		a.set(nil)
	})
}
