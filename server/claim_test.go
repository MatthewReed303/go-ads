// SPDX-License-Identifier: MIT

package server_test

import (
	"errors"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
)

func state(t *testing.T, c *client.Client, of ams.Addr) error {
	_, err := c.Device(of).State(t.Context())
	return err
}

// Two connections with one address, as two processes on one machine that do not choose
// one. A device of the router tells them apart. A program cannot, so the second waits
// until the first has ended, and never gets or ends what the first one has.
func TestOneAddressTwice(t *testing.T) {
	withLocal(t, nil, func(t *testing.T, r localRouter) {
		s := device(t, helper, 7)
		r.serve(t, s)
		first, second := r.client(t), r.client(t)
		var samples atomic.Int32
		h, err := first.Device(helper).Open(t.Context(), "Main.x")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.Subscribe(t.Context(), client.SubscribeRequest{Mode: adscodec.TransCyclic}, func(client.Sample) { samples.Add(1) }); err != nil {
			t.Fatal(err)
		}
		if err := state(t, second, plc); err != nil {
			t.Error("a device:", err)
		}
		code(t, "a program", state(t, second, helper), adscodec.CodeBusy)
		shut(t, second)
		samples.Store(0)
		time.Sleep(time.Second)
		if _, err := h.Read(t.Context()); err != nil || samples.Load() == 0 {
			t.Errorf("%v, %d samples", err, samples.Load())
		}
		// The next connection, with the same address, gets nothing of the last one. What
		// that one had ends before the first request of the next.
		shut(t, first)
		synctest.Wait() // until the router has seen it: the address is busy before that
		again := r.client(t)
		h, err = again.Device(helper).Open(t.Context(), "Main.x")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetValue("Main.x", []byte{8, 0}); err != nil {
			t.Error(err)
		}
		time.Sleep(time.Second)
		if _, err := h.Read(t.Context()); err != nil {
			t.Error(err)
		}
		if n, l := again.Stats().Unmatched, s.Clients(); n != 0 || len(l) != 1 || l[0].Subscriptions != 0 || l[0].Handles != 1 {
			t.Errorf("%d samples, %+v", n, l)
		}
		shut(t, again)
		_ = s.Close()
	})
}

// A program is told when a client ends that it got a request of, whatever it answered:
// it may keep something for the address, and the router does not know what.
func TestToldAboutTheEnd(t *testing.T) {
	add, _ := adscodec.AddNotificationRequest{Group: 1, Length: 1, Mode: adscodec.TransOnChange}.Append(nil)
	one, two := adscodec.AppendHandle(nil, 1), adscodec.AppendHandle(nil, 2)
	ok, no := adscodec.AppendResult(nil, adscodec.CodeOK), adscodec.AppendResult(nil, adscodec.CodeInvalidIndexGroup)
	type step struct {
		cmd    uint16
		data   []byte
		answer []byte // nil for none
		code   adscodec.ReturnCode
	}
	for name, c := range map[string]struct {
		steps []step
		told  bool
	}{
		"nothing subscribed": {[]step{{adscodec.CmdReadState, nil, slices.Concat(ok, two), 0}}, true},
		"subscribed":         {[]step{{adscodec.CmdAddNotification, add, slices.Concat(ok, one), 0}}, true},
		"no answer":          {[]step{{adscodec.CmdAddNotification, add, nil, 0}}, true},
		"refused":            {[]step{{adscodec.CmdAddNotification, add, slices.Concat(no, two), 0}}, true},
		"refused, header":    {[]step{{adscodec.CmdAddNotification, add, []byte{}, adscodec.CodeServiceNotSupported}}, true},
		"deleted":            {[]step{{adscodec.CmdAddNotification, add, slices.Concat(ok, one), 0}, {adscodec.CmdDeleteNotification, one, ok, 0}}, true},
		"another deleted":    {[]step{{adscodec.CmdAddNotification, add, slices.Concat(ok, one), 0}, {adscodec.CmdDeleteNotification, two, ok, 0}}, true},
		"no handle":          {[]step{{adscodec.CmdAddNotification, add, slices.Concat(ok, no[:1]), 0}}, true},
		"not deleted":        {[]step{{adscodec.CmdAddNotification, add, slices.Concat(ok, one), 0}, {adscodec.CmdDeleteNotification, one, no, 0}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			withLocal(t, nil, func(t *testing.T, r localRouter) {
				p, s := play(t, r.conn(t)), play(t, r.conn(t))
				who, to := p.port(0), s.port(helper.Port)
				for _, step := range c.steps {
					p.send(ams.Header{Source: who, Target: to, Command: step.cmd}, step.data)
					h := s.next().Header
					if step.answer != nil {
						h = returned(h, h.InvokeID)
						h.ErrorCode = uint32(step.code)
						s.send(h, step.answer)
						p.next()
					}
				}
				_ = p.Close()
				synctest.Wait()
				if got := len(s.frames) == 1; got != c.told {
					t.Errorf("told: %t", got)
				}
				_ = s.Close()
			})
		})
	}
}

// The router remembers no more notifications of a client than the limit says, and forgets
// those that the program has ended.
func TestSubscriptionsAtProgram(t *testing.T) {
	withLocal(t, []server.Option{server.WithLimits(server.Limits{Subscriptions: 2})}, func(t *testing.T, r localRouter) {
		p, s := play(t, r.conn(t)), play(t, r.conn(t))
		who, to := p.port(0), s.port(helper.Port)
		add, _ := adscodec.AddNotificationRequest{Group: 1, Length: 1, Mode: adscodec.TransOnChange}.Append(nil)
		request := func(cmd uint16, data, answer []byte) {
			t.Helper()
			p.send(ams.Header{Source: who, Target: to, Command: cmd}, data)
			h := s.next().Header
			s.send(returned(h, h.InvokeID), answer)
			p.next()
		}
		full := func() bool {
			t.Helper()
			p.send(ams.Header{Source: who, Target: to, Command: adscodec.CmdAddNotification}, add)
			synctest.Wait()
			if len(s.frames) == 0 {
				p.next()
				return true
			}
			h := s.next().Header
			s.send(returned(h, h.InvokeID), adscodec.AppendResult(nil, adscodec.CodeInvalidIndexGroup))
			p.next()
			return false
		}
		handle := func(n uint32) []byte { return adscodec.AppendHandle(nil, n) }
		subscribe := func(n uint32) {
			t.Helper()
			request(adscodec.CmdAddNotification, add, append(adscodec.AppendResult(nil, adscodec.CodeOK), handle(n)...))
		}
		subscribe(1)
		subscribe(2)
		if !full() {
			t.Error("a third one")
		}
		// The program does not know it any more.
		request(adscodec.CmdDeleteNotification, handle(1), adscodec.AppendResult(nil, adscodec.CodeInvalidNotifyHandle))
		if full() {
			t.Error("the first one has ended")
		}
		subscribe(3)
		// It says that they have ended. A frame that nobody understands says nothing.
		for _, c := range []struct {
			data []byte
			full bool
		}{{[]byte{1}, true}, {nil, false}} {
			b := c.data
			if b == nil {
				b, _ = adscodec.AppendNotification(nil, []adscodec.Sample{{Handle: 2, Time: time.Now()}, {Handle: 3, Time: time.Now(), Data: []byte{1}}})
			}
			s.send(ams.Header{Source: to, Target: who, Command: adscodec.CmdNotification}, b)
			p.next()
			if got := full(); got != c.full {
				t.Errorf("%x: %t", b, got)
			}
		}
		_ = p.Close()
		_ = s.Close()
	})
}

// Nobody else than a program of this machine has an address with the NetID of its router.
func TestForeignLocalAddress(t *testing.T) {
	withLocal(t, []server.Option{server.InsecureAllowAnyClient()}, func(t *testing.T, r localRouter) {
		s := device(t, helper, 7)
		r.serve(t, s)
		c, err := client.Dial(t.Context(), "192.0.2.10", client.WithLocalAddr(ams.Addr{NetID: plc.NetID, Port: 40000}), client.WithDialer(r.ln.Dialer("192.0.2.20:50000")))
		if err != nil {
			t.Fatal(err)
		}
		code(t, "a program", state(t, c, helper), adscodec.CodeAccessDenied)
		shut(t, c)
		_ = s.Close()
	})
}

// A program can get requests as soon as it has its port, and not before it knows it.
func TestPortBeforeRequests(t *testing.T) {
	const programs = 300
	ended := make(chan struct{}, programs+4) // the connections that the router has closed
	r, err := server.NewRouter(server.WithEvents(func(e server.Event) {
		if e.Kind == server.ConnectionClosed {
			ended <- struct{}{}
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	join(t, &routed{Router: r}, device(t, plc, 1)) // so that the router knows its NetID without a program
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = r.ServeLocal(ln, plc.NetID) }()
	ctx := t.Context()
	for range 3 { // clients that go on asking while the program starts again
		c, err := client.Dial(ctx, ln.Addr().String(), client.WithRegistration(0))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close(); <-c.Done() }()
		go func() {
			for c.Err() == nil {
				_, _ = c.Device(helper).State(ctx)
			}
		}()
	}
	asker, err := client.Dial(ctx, ln.Addr().String(), client.WithRegistration(0))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = asker.Close(); <-asker.Done() }()
	for i := range programs {
		s := device(t, helper, byte(i))
		reg, err := s.Register(ctx, ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		// Its port is known, so it is reached at once, and it is this one that answers.
		if i%50 == 0 {
			if v, err := client.Read[any](ctx, asker.Device(helper), "Main.x"); err != nil || v != int64(i) {
				t.Fatalf("program %d: %v, %v", i, v, err)
			}
		}
		_ = s.Close()
		<-reg.Done()
		if st := s.Stats(); st.Malformed != 0 || st.Connections != 0 || st.Handlers != 0 || !errors.Is(reg.Err(), server.ErrClosed) {
			t.Fatalf("program %d: %+v, %v", i, st, reg.Err())
		}
	}
	// The port is free again: nobody is asked, and the router lost no frame on the way.
	for range 1000 {
		if _, err = asker.Device(helper).State(ctx); errors.Is(err, adscodec.CodeTargetPortNotFound) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	code(t, "after the last program", err, adscodec.CodeTargetPortNotFound)
	// A program gives its port back before it closes its connection, so a free port
	// does not say that the router has seen the end of the connection. Its event does.
	late := time.After(30 * time.Second) // only so that a lost event fails the test
	for i := range programs {
		select {
		case <-ended:
		case <-late:
			t.Fatalf("the router closed %d connections of %d: %+v", i, programs, r.Stats())
		}
	}
	if st := r.Stats(); st.Malformed != 0 || st.Connections != 4 {
		t.Errorf("%+v", st)
	}
}

// A router whose NetID is known through ServeLocal only, without a device of its own: a
// port of that NetID that nobody has is a port that was not found, as the documentation of
// Router says for another port on a known NetID. A NetID that it does not know is a machine
// that was not found.
func TestUnknownPortOfRouterWithoutDevices(t *testing.T) {
	route(t, nil, func(t *testing.T, r *routed) {
		l := localRouter{r, pipe.Listen("127.0.0.1:48898")}
		served := make(chan error, 1)
		go func() { served <- r.ServeLocal(l.local, plc.NetID) }()
		program := device(t, ams.Addr{NetID: plc.NetID, Port: 900}, 1) // a program with a port of its own choice
		reg := l.serve(t, program)
		defer func() { _ = reg.Close(); <-reg.Done() }()
		c := l.register(t, 0)
		defer shut(t, c)
		if _, err := c.Device(program.Addr()).State(t.Context()); err != nil {
			t.Fatal("the program that is there:", err)
		}
		_, err := c.Device(ams.Addr{NetID: plc.NetID, Port: 999}).State(t.Context())
		if !errors.Is(err, adscodec.CodeTargetPortNotFound) {
			t.Errorf("a port that nobody has on the NetID of the router: %v, want %v", err, adscodec.CodeTargetPortNotFound)
		}
		_, err = c.Device(ams.Addr{NetID: otherID, Port: 999}).State(t.Context())
		code(t, "a NetID that the router does not know", err, adscodec.CodeTargetMachineNotFound)
		_ = r.Close()
		if err := <-served; !errors.Is(err, server.ErrClosed) {
			t.Error(err)
		}
	})
}
