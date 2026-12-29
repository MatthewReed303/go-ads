// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/internal/transport"
	"github.com/otfabric/go-ads/server"
)

var helper = ams.Addr{NetID: plc.NetID, Port: 25000}

// localRouter is a router with a device, and a listener for programs on its machine.
type localRouter struct {
	*routed
	local *pipe.Listener
}

func withLocal(t *testing.T, opts []server.Option, test func(t *testing.T, r localRouter)) {
	t.Helper()
	route(t, opts, func(t *testing.T, r *routed) {
		join(t, r, device(t, plc, 1))
		l := localRouter{r, pipe.Listen("127.0.0.1:48898")}
		served := make(chan error, 1)
		go func() { served <- r.ServeLocal(l.local, plc.NetID) }()
		test(t, l)
		_ = r.Close()
		if err := <-served; !errors.Is(err, server.ErrClosed) {
			t.Error(err)
		}
	})
}

func (r localRouter) conn(t *testing.T) net.Conn {
	t.Helper()
	c, err := r.local.Dialer("127.0.0.1:50000")(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (r localRouter) register(t *testing.T, port uint16) *client.Client {
	t.Helper()
	c, err := client.Dial(t.Context(), "127.0.0.1", client.WithRegistration(port), client.WithDialer(r.local.Dialer("127.0.0.1:50000")))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// serve registers a server as a program.
func (r localRouter) serve(t *testing.T, s *server.Server) *server.Registration {
	t.Helper()
	reg, err := s.RegisterAt(t.Context(), r.conn(t))
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// raw is a program that the test plays.
type rawProgram struct {
	t *testing.T
	*transport.TCP
	frames chan rawFrame
}

type rawFrame struct {
	kind uint16
	ams.Header
	data []byte
}

func play(t *testing.T, c net.Conn) rawProgram {
	p := rawProgram{t, transport.NewTCP(c, 1<<20, time.Hour), make(chan rawFrame, 5000)}
	p.OnControl(func(kind uint16, data []byte) error {
		p.frames <- rawFrame{kind: kind, data: data}
		return nil
	})
	go func() {
		defer close(p.frames)
		for {
			h, err := p.Next()
			if err != nil {
				return
			}
			b, _ := p.Body()
			p.frames <- rawFrame{0, h, b}
		}
	}()
	return p
}

func (p rawProgram) control(kind uint16, data ...byte) []byte {
	p.t.Helper()
	if err := p.WriteControl(kind, data); err != nil {
		p.t.Fatal(err)
	}
	f := p.next()
	if f.kind != kind {
		p.t.Fatalf("frame %+v, want the answer of %#x", f, kind)
	}
	return f.data
}

// port registers one and returns its address, zero when it was refused.
func (p rawProgram) port(port uint16) ams.Addr {
	p.t.Helper()
	b := p.control(transport.KindPortConnect, transport.Port(port)...)
	return ams.Addr{NetID: ams.NetID(b[:6]), Port: binary.LittleEndian.Uint16(b[6:])}
}

func (p rawProgram) next() rawFrame {
	p.t.Helper()
	select {
	case f, ok := <-p.frames:
		if !ok {
			p.t.Fatal("the router closed the connection")
		}
		return f
	case <-time.After(10 * time.Second):
		p.t.Fatal("no frame")
		return rawFrame{}
	}
}

// silent checks that nothing comes.
func (p rawProgram) silent(what string) {
	p.t.Helper()
	synctest.Wait()
	select {
	case f := <-p.frames:
		p.t.Errorf("%s: %+v", what, f)
	default:
	}
}

func (p rawProgram) send(h ams.Header, data []byte) {
	p.t.Helper()
	h.Length = uint32(len(data))
	if h.StateFlags == 0 {
		h.StateFlags = adscodec.FlagCommand
	}
	if _, err := p.Write(append(h.Append(nil), data...)); err != nil {
		p.t.Error(err)
	}
}

// ask sends a request and returns the data behind the return code.
func (p rawProgram) ask(from, to ams.Addr, cmd uint16, id uint32, data []byte) (adscodec.ReturnCode, []byte) {
	p.t.Helper()
	p.send(ams.Header{Source: from, Target: to, Command: cmd, InvokeID: id}, data)
	f := p.next()
	if f.kind != 0 || f.Command != cmd || f.InvokeID != id || f.Target != from || f.Source != to {
		p.t.Fatalf("frame %+v is not the answer", f)
	}
	if f.ErrorCode != 0 {
		return adscodec.ReturnCode(f.ErrorCode), nil
	}
	code, rest, err := adscodec.SplitResult(f.data)
	if err != nil {
		p.t.Fatal(err)
	}
	return code, rest
}

func (p rawProgram) handle(from, to ams.Addr) uint32 {
	p.t.Helper()
	data, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("Main.x\x00")}.Append(nil)
	code, b := p.ask(from, to, adscodec.CmdReadWrite, 1, data)
	if code != adscodec.CodeOK {
		p.t.Fatal(code)
	}
	return binary.LittleEndian.Uint32(b[4:])
}

func (p rawProgram) read(from, to ams.Addr, handle uint32) adscodec.ReturnCode {
	p.t.Helper()
	code, _ := p.ask(from, to, adscodec.CmdRead, 1, adscodec.ReadRequest{Group: adscodec.GroupValueByHandle, Offset: handle, Length: 2}.Append(nil))
	return code
}

func returned(h ams.Header, id uint32) ams.Header {
	h.Target, h.Source, h.InvokeID = h.Source, h.Target, id
	h.StateFlags = adscodec.FlagCommand | adscodec.FlagResponse
	return h
}

func has(events []server.Event, kind server.EventKind, who ams.Addr) bool {
	return slices.ContainsFunc(events, func(e server.Event) bool { return e.Kind == kind && e.Source == who })
}

// Programs reach the devices of the router and each other, and a client with a route
// reaches both.
func TestLocalPrograms(t *testing.T) {
	withLocal(t, nil, func(t *testing.T, r localRouter) {
		reg := r.serve(t, device(t, helper, 7))
		if r.Stats(); reg.Err() != nil {
			t.Error(reg.Err())
		}
		first, next, remote := r.register(t, 0), r.register(t, 0), r.client(t)
		defer shut(t, first)
		defer shut(t, next)
		defer shut(t, remote)
		if a, b := first.LocalAddr(), next.LocalAddr(); a != (ams.Addr{NetID: plc.NetID, Port: 32768}) || b.Port != 32769 {
			t.Error(a, b)
		}
		ctx := t.Context()
		samples := make(chan byte, 10)
		for _, c := range []*client.Client{first, next, remote} {
			for addr, want := range map[ams.Addr]int64{plc: 1, helper: 7} {
				d := c.Device(addr)
				if v, err := client.Read[any](ctx, d, "Main.x"); err != nil || v != want {
					t.Errorf("%s from %s: %v, %v", addr, c.LocalAddr(), v, err)
				}
				h, err := d.Open(ctx, "Main.x")
				if err != nil {
					t.Fatal(err)
				}
				sub, err := h.Subscribe(ctx, client.SubscribeRequest{}, func(s client.Sample) { samples <- s.Data[0] })
				if err != nil {
					t.Fatal(err)
				}
				if v := <-samples; int64(v) != want {
					t.Errorf("sample %d", v)
				}
				if err := errors.Join(sub.Unsubscribe(ctx), h.Close(ctx)); err != nil {
					t.Error(err)
				}
			}
		}
		_ = reg.Close()
		_ = reg.Close()
		if !errors.Is(reg.Err(), server.ErrClosed) {
			t.Error(reg.Err())
		}
		_, err := first.Device(helper).State(ctx)
		code(t, "after the end of the program", err, adscodec.CodeTargetPortNotFound)
		// Events come from a goroutine of their own.
		waitFor(t, func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return has(r.events, server.ProgramRegistered, helper) && has(r.events, server.ClientEnded, helper)
		})
	})
}

func TestPortRefused(t *testing.T) {
	withLocal(t, []server.Option{server.WithLimits(server.Limits{Clients: 12})}, func(t *testing.T, r localRouter) {
		p := play(t, r.conn(t))
		if got := p.port(25000); got != helper {
			t.Fatal(got)
		}
		for _, port := range []uint16{25000, plc.Port} {
			if got := p.port(port); got != (ams.Addr{}) {
				t.Errorf("port %d: %s", port, got)
			}
		}
		_, err := client.Dial(t.Context(), "127.0.0.1", client.WithRegistration(25000), client.WithDialer(r.local.Dialer("127.0.0.1:50000")))
		if !errors.Is(err, client.ErrPortRefused) {
			t.Error(err)
		}
		if _, err := device(t, helper, 1).RegisterAt(t.Context(), r.conn(t)); !errors.Is(err, server.ErrPortRefused) {
			t.Error(err)
		}
		if err := r.Add(device(t, helper, 1)); !errors.Is(err, server.ErrDevice) {
			t.Error(err)
		}
		if a, b, c := p.port(0), p.port(0), p.port(0); a.Port != 32768 || b.Port != 32769 || c != (ams.Addr{}) {
			t.Error(a, b, c)
		}
		// To give back a port that is not one's own changes nothing.
		other := play(t, r.conn(t))
		if got := other.control(transport.KindPortClose, transport.Port(25000)...); !bytes.Equal(got, make([]byte, 4)) {
			t.Errorf("%x", got)
		}
		if got := p.control(transport.KindNetID); !bytes.Equal(got, plc.NetID[:]) {
			t.Errorf("%x", got)
		}
		if got := p.control(transport.KindRuntime, 0, 0, 0, 0); !bytes.Equal(got, []byte{1, 0, 0, 0}) {
			t.Errorf("%x", got)
		}
		p.control(transport.KindPortClose, transport.Port(32768)...)
		if a := p.port(0); a.Port != 32770 {
			t.Errorf("%s: a number comes back as late as possible", a)
		}
		if err := other.WriteControl(0x77, nil); err != nil {
			t.Error(err)
		}
		if _, open := <-other.frames; open {
			t.Error("a frame that is not known")
		}
	})
}

// Two programs on one connection, or two addresses of one client with a route: what
// one holds is nothing to the other.
func TestOwnHandles(t *testing.T) {
	withLocal(t, nil, func(t *testing.T, r localRouter) {
		local := play(t, r.conn(t))
		one, two := local.port(0), local.port(0)
		far, err := r.ln.Dialer("192.0.2.20:50000")(t.Context(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		remote := play(t, far)
		for _, c := range []struct {
			p        rawProgram
			one, two ams.Addr
		}{{local, one, two}, {remote, source, ams.Addr{NetID: source.NetID, Port: source.Port + 1}}} {
			h := c.p.handle(c.one, plc)
			if got := c.p.read(c.two, plc, h); got != adscodec.CodeSymbolNotFound {
				t.Errorf("read with the handle of another: %v", got)
			}
			if got, _ := c.p.ask(c.two, plc, adscodec.CmdWrite, 2, releaseHandle(h)); got != adscodec.CodeSymbolNotFound {
				t.Errorf("release: %v", got)
			}
			if got := c.p.read(c.one, plc, h); got != adscodec.CodeOK {
				t.Errorf("own handle: %v", got)
			}
			add, _ := adscodec.AddNotificationRequest{Group: adscodec.GroupValueByHandle, Offset: h, Length: 2, Mode: adscodec.TransOnChange, Cycle: time.Minute, MaxDelay: time.Minute}.Append(nil)
			got, b := c.p.ask(c.one, plc, adscodec.CmdAddNotification, 3, add)
			if got != adscodec.CodeOK {
				t.Fatal(got)
			}
			if got, _ := c.p.ask(c.two, plc, adscodec.CmdDeleteNotification, 4, b); got != adscodec.CodeInvalidNotifyHandle {
				t.Errorf("unsubscribe: %v", got)
			}
		}
		clients := r.Clients()
		if len(clients) != 4 || clients[0].Client != one || clients[0].Handles != 1 || clients[0].Subscriptions != 1 || clients[1].Handles != 0 || clients[2].Client != source {
			t.Errorf("%+v", clients)
		}
		// With its port, everything of the first program ends, and nothing of the second.
		h := local.handle(two, plc)
		local.control(transport.KindPortClose, transport.Port(one.Port)...)
		if got := local.read(two, plc, h); got != adscodec.CodeOK {
			t.Error(got)
		}
		if clients := r.Clients(); len(clients) != 3 || clients[0].Client != two {
			t.Errorf("%+v", clients)
		}
		_ = local.Close()
		_ = remote.Close()
	})
}

func releaseHandle(h uint32) []byte {
	b, _ := adscodec.WriteRequest{Group: adscodec.GroupReleaseHandle, Data: adscodec.AppendHandle(nil, h)}.Append(nil)
	return b
}

// Nobody can send as somebody else.
func TestSourceOfProgram(t *testing.T) {
	withLocal(t, nil, func(t *testing.T, r localRouter) {
		victim, p := play(t, r.conn(t)), play(t, r.conn(t))
		theirs, mine := victim.port(0), p.port(0)
		state := func(from ams.Addr, flags uint16) {
			p.send(ams.Header{Source: from, Target: plc, Command: adscodec.CmdReadState, StateFlags: flags}, nil)
		}
		state(theirs, 0)
		state(ams.Addr{NetID: another.NetID, Port: mine.Port}, 0)
		state(ams.Addr{NetID: plc.NetID, Port: 1}, 0)
		state(mine, 0x100)                                      // no ADS command
		state(mine, adscodec.FlagCommand|adscodec.FlagResponse) // an answer to nothing
		p.silent("an address of another one")
		victim.silent("an answer to a request that it did not send")
		if s := r.Stats(); s.Unrouted != 4 || s.Malformed != 1 || s.Requests != 0 {
			t.Errorf("%+v", s)
		}
		if got, _ := p.ask(mine, plc, adscodec.CmdReadState, 9, nil); got != adscodec.CodeOK {
			t.Error(got)
		}
		for to, want := range map[ams.Addr]adscodec.ReturnCode{{NetID: plc.NetID, Port: 5}: adscodec.CodeTargetPortNotFound, {NetID: source.NetID, Port: 5}: adscodec.CodeTargetMachineNotFound} {
			if got, _ := p.ask(mine, to, adscodec.CmdReadState, 9, nil); got != want {
				t.Errorf("%s: %v", to, got)
			}
		}
		_ = victim.Close()
		_ = p.Close()
	})
}

// A port that gets a new owner: an answer for the old one does not reach the new one,
// also when both use the same invoke ID.
func TestNextOwnerOfPort(t *testing.T) {
	withLocal(t, nil, func(t *testing.T, r localRouter) {
		s := device(t, second, 2)
		running, goOn, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
		if err := s.HandleRead(0x4000, func(ctx context.Context, _ server.Request) ([]byte, error) {
			running <- struct{}{}
			<-goOn
			if ctx.Err() != nil {
				close(ended)
			}
			return []byte{1, 2}, nil
		}); err != nil {
			t.Fatal(err)
		}
		join(t, r.routed, s)
		server := play(t, r.conn(t))
		server.port(helper.Port)
		asked := adscodec.ReadRequest{Group: 0x4000, Length: 2}.Append(nil)
		answer := append([]byte{0, 0, 0, 0, 2, 0, 0, 0}, 8, 9)

		old := play(t, r.conn(t))
		who := old.port(40000)
		old.send(ams.Header{Source: who, Target: helper, Command: adscodec.CmdRead, InvokeID: 5}, asked)
		first := server.next()
		old.send(ams.Header{Source: who, Target: second, Command: adscodec.CmdRead, InvokeID: 6}, asked)
		<-running
		add, _ := adscodec.AddNotificationRequest{Group: 1, Length: 1, Mode: adscodec.TransOnChange}.Append(nil)
		old.send(ams.Header{Source: who, Target: helper, Command: adscodec.CmdAddNotification, InvokeID: 7}, add)
		server.next()
		old.control(transport.KindPortClose, transport.Port(who.Port)...)

		now := play(t, r.conn(t))
		if now.port(40000) != who {
			t.Fatal("not free")
		}
		if f := server.next(); f.Command != adscodec.CmdNotification || f.ErrorCode != uint32(adscodec.CodeTargetPortNotFound) || f.Source != who || f.StateFlags != 5 {
			t.Errorf("%+v", f)
		}
		now.send(ams.Header{Source: who, Target: helper, Command: adscodec.CmdRead, InvokeID: 5}, asked)
		later := server.next()
		if later.Source != first.Source || later.InvokeID == first.InvokeID {
			t.Errorf("%+v and %+v cannot be told apart", first.Header, later.Header)
		}
		server.send(returned(first.Header, first.InvokeID), answer)
		close(goOn)
		<-ended
		now.silent("an answer for the program before")
		old.silent("an answer after the end")

		// The server was told that the one before is gone. A notification that was on its way
		// goes nowhere: returned now, it would end what the next one has.
		note, _ := adscodec.AppendNotification(nil, []adscodec.Sample{{Handle: 1, Time: time.Now(), Data: []byte{1}}})
		server.send(ams.Header{Source: helper, Target: who, Command: adscodec.CmdNotification}, note)
		server.silent("a notification that came back")
		now.silent("a notification for the program before")

		server.send(returned(later.Header, later.InvokeID), answer)
		if f := now.next(); f.InvokeID != 5 || !bytes.Equal(f.data, answer) {
			t.Errorf("%+v", f)
		}
		server.send(returned(later.Header, later.InvokeID), answer) // once more
		wrong := returned(later.Header, 0)
		now.send(ams.Header{Source: who, Target: helper, Command: adscodec.CmdRead, InvokeID: 8}, asked)
		wrong.InvokeID, wrong.Command = server.next().InvokeID, adscodec.CmdWrite
		server.send(wrong, answer)
		now.silent("an answer that does not fit")
		for _, p := range []rawProgram{server, old, now} {
			_ = p.Close()
		}
	})
}

// What a client holds at a registered program ends with its port, however it was made: the
// next owner of the port number has none of it.
func TestNextOwnerAtProgram(t *testing.T) {
	for _, kind := range []string{"a handle", "a notification", "a notification of a sum"} {
		t.Run(kind, func(t *testing.T) {
			withLocal(t, nil, func(t *testing.T, r localRouter) {
				s := device(t, helper, 7)
				reg := r.serve(t, s)
				defer func() { _ = reg.Close() }()
				samples := func(p rawProgram) (handles []uint32) {
					t.Helper()
					time.Sleep(time.Second)
					synctest.Wait()
					for len(p.frames) > 0 {
						f := <-p.frames
						if f.Command != adscodec.CmdNotification {
							continue
						}
						n, err := adscodec.ParseNotification(f.data, false)
						if err != nil {
							t.Fatal(err)
						}
						for sample := range n.Samples() {
							handles = append(handles, sample.Handle)
						}
					}
					return handles
				}
				add := func(handle uint32) []byte {
					b, _ := adscodec.AddNotificationRequest{Group: adscodec.GroupValueByHandle, Offset: handle, Length: 2, Mode: adscodec.TransOnChange}.Append(nil)
					return b
				}

				old := play(t, r.conn(t))
				who := old.port(41234)
				h := old.handle(who, helper)
				switch kind {
				case "a notification":
					if code, _ := old.ask(who, helper, adscodec.CmdAddNotification, 2, add(h)); code != adscodec.CodeOK {
						t.Fatal(code)
					}
				case "a notification of a sum":
					sum, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupSumAddNotification, Offset: 1, ReadLength: 8, Data: add(h)}.Append(nil)
					code, b := old.ask(who, helper, adscodec.CmdReadWrite, 2, sum)
					if code != adscodec.CodeOK {
						t.Fatal(code)
					}
					made, err := adscodec.ParseSumHandles(b[4:], 1)
					if err != nil || made[0].Code != adscodec.CodeOK {
						t.Fatal(err, made)
					}
					// The client of a sum gets its samples.
					if got := samples(old); !slices.Equal(got, []uint32{made[0].Handle}) {
						t.Errorf("samples of the handles %v, want one of %d", got, made[0].Handle)
					}
				}
				_ = old.Close() // without giving the port back
				synctest.Wait()
				if left := s.Clients(); len(left) != 0 {
					t.Errorf("the program keeps %+v", left)
				}

				now := play(t, r.conn(t))
				if got := now.port(who.Port); got != who {
					t.Fatal("the port is not free:", got)
				}
				if code := now.read(who, helper, h); code != adscodec.CodeSymbolNotFound {
					t.Error("a read with the handle of the owner before:", code)
				}
				mine := now.handle(who, helper)
				code, b := now.ask(who, helper, adscodec.CmdAddNotification, 3, add(mine))
				if code != adscodec.CodeOK {
					t.Fatal(code)
				}
				own, _ := adscodec.ParseHandle(b)
				samples(now) // the first one
				if err := s.SetValue("Main.x", []byte{9, 0}); err != nil {
					t.Fatal(err)
				}
				if got := samples(now); !slices.Equal(got, []uint32{own}) {
					t.Errorf("samples of the handles %v, want one of %d", got, own)
				}
				_ = now.Close()
			})
		})
	}
}

// Who waits for a program that ends gets an answer, with a route as well as without.
func TestProgramEndsWithRequests(t *testing.T) {
	withLocal(t, nil, func(t *testing.T, r localRouter) {
		p := play(t, r.conn(t))
		local, remote := r.register(t, 0), r.client(t)
		defer shut(t, local)
		defer shut(t, remote)
		for _, crash := range []bool{false, true} {
			p.port(helper.Port)
			errs := make(chan error)
			for _, c := range []*client.Client{local, remote} {
				go func() { _, err := c.Device(helper).State(t.Context()); errs <- err }()
				p.next()
			}
			if crash {
				_ = p.Close()
			} else {
				p.control(transport.KindPortClose, transport.Port(helper.Port)...)
			}
			for range 2 {
				code(t, "waiting", <-errs, adscodec.CodeTargetPortNotFound)
			}
		}
	})
}

// Our router tells a server at once that a client with a subscription is gone.
func TestClientOfProgramEnds(t *testing.T) {
	withLocal(t, nil, func(t *testing.T, r localRouter) {
		s := device(t, helper, 7)
		reg := r.serve(t, s)
		stays, goes := r.register(t, 0), r.register(t, 0)
		defer shut(t, stays)
		for _, c := range []*client.Client{stays, goes} {
			h, err := c.Device(helper).Open(t.Context(), "Main.x")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.Subscribe(t.Context(), client.SubscribeRequest{}, func(client.Sample) {}); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(time.Second)
		gone := goes.LocalAddr()
		shut(t, goes)
		synctest.Wait()
		if left := s.Clients(); len(left) != 1 || left[0].Client != stays.LocalAddr() || left[0].Handles != 1 || left[0].Subscriptions != 1 {
			t.Errorf("%s has gone: %+v", gone, left)
		}
		_ = s.Close()
		if !errors.Is(reg.Err(), server.ErrClosed) {
			t.Error(reg.Err())
		}
	})
}

// ReleaseClient ends one client, and what it has running.
func TestReleaseClient(t *testing.T) {
	withLocal(t, nil, func(t *testing.T, r localRouter) {
		s := device(t, helper, 7)
		running, ended := make(chan struct{}), make(chan struct{})
		if err := s.HandleRead(0x4000, func(ctx context.Context, _ server.Request) ([]byte, error) {
			close(running)
			<-ctx.Done()
			close(ended)
			return nil, nil
		}); err != nil {
			t.Fatal(err)
		}
		r.serve(t, s)
		c := r.register(t, 0)
		defer shut(t, c)
		h, err := c.Device(helper).Open(t.Context(), "Main.x")
		if err != nil {
			t.Fatal(err)
		}
		answer := make(chan error)
		go func() { _, err := c.Device(helper).Read(t.Context(), 0x4000, 0, 1); answer <- err }()
		<-running
		synctest.Wait() // the request before it has its answer, and ends after that
		list := s.Clients()
		if len(list) != 1 || list[0].Requests != 1 || list[0].Device != helper || list[0].LastRequest.IsZero() {
			t.Fatalf("%+v", list)
		}
		if s.ReleaseClient(list[0].ConnID, plc) || s.ReleaseClient(list[0].ConnID+1, list[0].Client) {
			t.Error("another client")
		}
		if !s.ReleaseClient(list[0].ConnID, list[0].Client) || s.ReleaseClient(list[0].ConnID, list[0].Client) {
			t.Error("released once")
		}
		<-ended
		if err := <-answer; !errors.Is(err, client.ErrTimeout) {
			t.Error(err)
		}
		_, err = h.Read(t.Context())
		code(t, "handle", err, adscodec.CodeSymbolNotFound)
		_ = s.Close()
	})
}

// Clients that hold nothing make room for others.
func TestClientLimit(t *testing.T) {
	withLocal(t, []server.Option{server.WithLimits(server.Limits{Clients: 8})}, func(t *testing.T, r localRouter) {
		c, err := r.ln.Dialer("192.0.2.20:50000")(t.Context(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		p := play(t, c)
		who := func(port uint16) ams.Addr { return ams.Addr{NetID: source.NetID, Port: port} }
		for port := range uint16(20) {
			if got, _ := p.ask(who(port), plc, adscodec.CmdReadState, 1, nil); got != adscodec.CodeOK {
				t.Fatal(port, got)
			}
		}
		first, next := p.handle(who(100), plc), p.handle(who(101), plc)
		if p.send(ams.Header{Source: who(102), Target: plc, Command: adscodec.CmdReadState}, nil); p.next().ErrorCode != uint32(adscodec.CodeNoMemory) {
			t.Error("a third client that holds something")
		}
		// That was the share of one connection: there is room for others.
		if other := r.client(t); state(t, other, plc) != nil {
			t.Error("one connection has locked out another")
		} else {
			shut(t, other)
		}
		if a, b := p.read(who(100), plc, first), p.read(who(101), plc, next); a != adscodec.CodeOK || b != adscodec.CodeOK {
			t.Error(a, b)
		}
		_ = p.Close()
	})
}

// A program that answers nothing, or does not even read, costs the others nothing but
// their requests to it.
func TestDeafProgram(t *testing.T) {
	withLocal(t, []server.Option{server.WithLimits(server.Limits{Memory: 1 << 20})}, func(t *testing.T, r localRouter) {
		p, deaf := play(t, r.conn(t)), r.conn(t)
		who := p.port(0)
		tcp, to, err := transport.Register(t.Context(), deaf, helper.Port, 1<<20, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		busy := 0
		for i := range uint32(20) {
			p.send(ams.Header{Source: who, Target: to, Command: adscodec.CmdWrite, InvokeID: i}, make([]byte, 50_000))
			synctest.Wait()
		}
		for len(p.frames) > 0 {
			f := p.next()
			if code, _, _ := adscodec.SplitResult(f.data); code != adscodec.CodeBusy {
				t.Errorf("%+v", f)
			}
			busy++
		}
		if busy < 10 || busy > 16 {
			t.Errorf("%d of 20 requests refused", busy)
		}
		if got, _ := p.ask(who, plc, adscodec.CmdReadState, 9, nil); got != adscodec.CodeOK {
			t.Error(got)
		}
		_ = p.Close()
		_ = tcp.Close()
	})
}

func TestUnansweredRequests(t *testing.T) {
	withLocal(t, []server.Option{server.WithLimits(server.Limits{Clients: 12})}, func(t *testing.T, r localRouter) {
		p, mute := play(t, r.conn(t)), play(t, r.conn(t))
		who, to := p.port(0), mute.port(helper.Port)
		state := ams.Header{Source: who, Target: to, Command: adscodec.CmdReadState}
		for range 256 {
			p.send(state, nil)
			mute.next()
		}
		if got, _ := p.ask(who, to, adscodec.CmdReadState, 9, nil); got != adscodec.CodeBusy {
			t.Error(got)
		}
		// That was the share of one connection.
		more := play(t, r.conn(t))
		more.send(ams.Header{Source: more.port(0), Target: to, Command: adscodec.CmdReadState}, nil)
		mute.next()
		more.silent("a request that goes to the program")
		_ = more.Close()
		if f := mute.next(); f.Command != adscodec.CmdNotification || f.ErrorCode != uint32(adscodec.CodeTargetPortNotFound) {
			t.Errorf("the program is told that a client has ended: %+v", f)
		}
		time.Sleep(2 * time.Minute)
		p.send(state, nil)
		mute.next()
		p.silent("a request that goes to the program")

		// As many clients as the limit can ask a program for notifications.
		c, err := r.ln.Dialer("192.0.2.20:50000")(t.Context(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		far := play(t, c)
		add, _ := adscodec.AddNotificationRequest{Group: 1, Length: 1, Mode: adscodec.TransOnChange}.Append(nil)
		for port := range uint16(3) {
			at := ams.Addr{NetID: source.NetID, Port: 100 + port}
			far.send(ams.Header{Source: at, Target: to, Command: adscodec.CmdReadState}, nil)
			h := mute.next().Header
			mute.send(returned(h, h.InvokeID), make([]byte, 8))
			far.next()
		}
		// The program may have something for each of them, so none makes room.
		if got, _ := far.ask(ams.Addr{NetID: source.NetID, Port: 1}, to, adscodec.CmdReadState, 1, nil); got != adscodec.CodeNoMemory {
			t.Error(got)
		}
		c, err = r.ln.Dialer("192.0.2.20:50001")(t.Context(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		thief := play(t, c)
		if got, _ := thief.ask(ams.Addr{NetID: source.NetID, Port: 100}, to, adscodec.CmdReadState, 1, nil); got != adscodec.CodeBusy {
			t.Error("the address of a client that is there:", got)
		}
		_ = thief.Close()
		for port := range uint16(3) {
			far.send(ams.Header{Source: ams.Addr{NetID: source.NetID, Port: 100 + port}, Target: to, Command: adscodec.CmdAddNotification}, add)
			mute.next()
		}
		if got, _ := far.ask(ams.Addr{NetID: source.NetID, Port: 4}, to, adscodec.CmdAddNotification, 1, add); got != adscodec.CodeNoMemory {
			t.Error(got)
		}
		// When the connection ends, the program is told for each, and what comes later is
		// returned.
		_ = far.Close()
		for range 3 {
			if f := mute.next(); f.Command != adscodec.CmdNotification || f.ErrorCode != uint32(adscodec.CodeTargetPortNotFound) || f.Source.NetID != source.NetID {
				t.Errorf("%+v", f)
			}
		}
		mute.silent("a client that is not there")
		mute.send(ams.Header{Source: to, Target: ams.Addr{NetID: source.NetID, Port: 1}, Command: adscodec.CmdNotification}, []byte{1})
		if f := mute.next(); f.ErrorCode != uint32(adscodec.CodeTargetPortNotFound) {
			t.Errorf("%+v", f)
		}
		_ = p.Close()
		_ = mute.Close()
	})
}

// Without memory for a frame, a request is refused and an answer is dropped.
func TestForwardWithoutMemory(t *testing.T) {
	withLocal(t, []server.Option{server.WithLimits(server.Limits{Memory: 4096})}, func(t *testing.T, r localRouter) {
		p, s := play(t, r.conn(t)), play(t, r.conn(t))
		who, to := p.port(0), s.port(helper.Port)
		if got, _ := p.ask(who, to, adscodec.CmdWrite, 1, make([]byte, 5000)); got != adscodec.CodeNoMemory {
			t.Error(got)
		}
		p.send(ams.Header{Source: who, Target: to, Command: adscodec.CmdRead, InvokeID: 2}, nil)
		h := s.next().Header
		s.send(returned(h, h.InvokeID), make([]byte, 5000))
		p.silent("an answer that is too large")
		if n := r.Stats().Unrouted; n != 1 {
			t.Error(n)
		}
		_ = p.Close()
		_ = s.Close()
	})
}

func TestServeLocalRefused(t *testing.T) {
	r, err := server.NewRouter()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	if err := r.ServeLocal(pipe.Listen("192.0.2.10:48898"), plc.NetID); err == nil {
		t.Error("an address that others can reach")
	}
	if err := r.ServeLocal(pipe.Listen("127.0.0.1:48898"), ams.NetID{}); err == nil {
		t.Error("no NetID")
	}
	ln := pipe.Listen("127.0.0.1:48898")
	_ = ln.Close()
	if err := r.ServeLocal(ln, plc.NetID); err == nil {
		t.Error("a closed listener")
	}
	if err := r.ServeLocal(pipe.Listen("127.0.0.1:48898"), another.NetID); err == nil {
		t.Error("another NetID than before")
	}
}

func TestRegisterRefused(t *testing.T) {
	withLocal(t, nil, func(t *testing.T, r localRouter) {
		ctx := t.Context()
		for _, o := range []server.Option{server.InsecureAllowAnyClient(), server.WithRoute(clientID, clientIP)} {
			s, err := server.New(helper, o)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Register(ctx, "127.0.0.1:1"); !errors.Is(err, server.ErrDevice) {
				t.Error(err)
			}
			_ = s.Close()
		}
		if _, err := device(t, ams.Addr{NetID: plc.NetID}, 1).Register(ctx, "127.0.0.1:1"); !errors.Is(err, server.ErrDevice) {
			t.Error(err)
		}
		if _, err := device(t, another, 1).RegisterAt(ctx, r.conn(t)); !errors.Is(err, server.ErrPortRefused) { // 851 is that of the device
			t.Error(err)
		}
		if _, err := device(t, ams.Addr{NetID: another.NetID, Port: 99}, 1).RegisterAt(ctx, r.conn(t)); !errors.Is(err, server.ErrDevice) {
			t.Error(err)
		}
		joined := device(t, second, 1)
		join(t, r.routed, joined)
		if err := r.Remove(second); err != nil {
			t.Fatal(err)
		}
		other, err := server.NewRouter()
		if err != nil {
			t.Fatal(err)
		}
		if err := other.Add(joined); err != nil {
			t.Fatal(err)
		}
		if _, err := joined.RegisterAt(ctx, r.conn(t)); err == nil {
			t.Error("a server of a router")
		}
		_ = other.Close()
		closed := device(t, second, 1)
		_ = closed.Close()
		if _, err := closed.RegisterAt(ctx, r.conn(t)); !errors.Is(err, server.ErrClosed) {
			t.Error(err)
		}
		// It does not ask for a port that it cannot use: the router gets the end of the connection only.
		near, far := net.Pipe()
		got := make(chan int64, 1)
		go func() { n, _ := io.Copy(io.Discard, far); got <- n }()
		if _, err := closed.RegisterAt(ctx, near); !errors.Is(err, server.ErrClosed) {
			t.Error(err)
		}
		if n := <-got; n != 0 {
			t.Errorf("sent %d bytes", n)
		}
		full, err := server.New(helper, server.WithLimits(server.Limits{Connections: 1}))
		if err != nil {
			t.Fatal(err)
		}
		reg := r.serve(t, full)
		if _, err := full.RegisterAt(ctx, r.conn(t)); err == nil {
			t.Error("the port is taken")
		}
		conn, router := fakeRouter(t, helper)
		if _, err := full.RegisterAt(ctx, conn); err == nil || !strings.Contains(err.Error(), "connection limit") {
			t.Errorf("no room: %v", err)
		}
		_ = router.Close()
		_ = reg.Close()
		_ = full.Close()
	})
}

// fakeRouter gives the port and then does what the test says.
func fakeRouter(t *testing.T, addr ams.Addr) (net.Conn, rawProgram) {
	a, b := pipe.Conns("127.0.0.1:50000", "127.0.0.1:48898")
	r := rawProgram{t, transport.NewTCP(b, 1<<20, time.Hour), make(chan rawFrame, 100)}
	go func() {
		defer close(r.frames)
		r.OnControl(func(kind uint16, data []byte) error {
			if kind == transport.KindPortConnect {
				return r.WriteControl(kind, append(addr.NetID[:], transport.Port(addr.Port)...))
			}
			r.frames <- rawFrame{kind: kind, data: data}
			return nil
		})
		for {
			h, err := r.Next()
			if err != nil {
				return
			}
			r.frames <- rawFrame{Header: h}
		}
	}()
	return a, r
}

func TestRegistrationEnds(t *testing.T) {
	for name, c := range map[string]struct {
		do   func(r rawProgram)
		want error
	}{
		"router stops":    {func(r rawProgram) { _ = r.WriteControl(transport.KindRouterNote, make([]byte, 4)) }, server.ErrRouterStopped},
		"connection lost": {func(r rawProgram) { _ = r.Close() }, nil},
		"unknown frame":   {func(r rawProgram) { _ = r.WriteControl(0x99, nil) }, transport.ErrFraming},
	} {
		synctest.Test(t, func(t *testing.T) {
			s := device(t, helper, 1)
			conn, r := fakeRouter(t, helper)
			reg, err := s.RegisterAt(t.Context(), conn)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.WriteControl(transport.KindRouterNote, []byte{1, 0, 0, 0}); err != nil { // it started: nothing to do
				t.Fatal(err)
			}
			r.send(ams.Header{Source: source, Target: helper, Command: adscodec.CmdReadState, StateFlags: 5}, nil)
			r.silent("an answer to nothing")
			if s.Stats().Malformed != 1 {
				t.Errorf("%+v", s.Stats())
			}
			start := time.Now()
			c.do(r)
			<-reg.Done()
			if err := reg.Err(); err == nil || c.want != nil && !errors.Is(err, c.want) {
				t.Errorf("%s: %v", name, err)
			}
			if d := time.Since(start); d > 0 {
				t.Errorf("%s: after %v", name, d)
			}
			_ = r.Close()
			_ = s.Close()
		})
	}
}

// Close gives the port back, and does not wait forever for a router that says nothing.
func TestGiveBackPort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := device(t, helper, 1)
		conn, r := fakeRouter(t, helper)
		reg, err := s.RegisterAt(t.Context(), conn)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		go func() {
			f := r.next()
			if f.kind != transport.KindPortClose || !bytes.Equal(f.data, transport.Port(helper.Port)) {
				t.Errorf("%+v", f)
			}
			r.send(ams.Header{Source: source, Target: helper, Command: adscodec.CmdReadState}, nil) // too late
			_ = r.WriteControl(transport.KindRouterNote, []byte{1, 0, 0, 0})
		}()
		_ = reg.Close()
		if d := time.Since(start); d != transport.GiveBack {
			t.Errorf("after %v", d)
		}
		if n := s.Stats().Requests; n != 0 {
			t.Errorf("%d requests after the end", n)
		}
		_ = r.Close()
		_ = s.Close()
	})
}

func TestUnixSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "ads") // that of the test is too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := server.NewRouter()
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- r.ServeLocal(ln, plc.NetID) }()
	ctx := t.Context()
	s := device(t, helper, 7)
	if _, err := s.Register(ctx, "unix:"+path); err != nil {
		t.Fatal(err)
	}
	c, err := client.Dial(ctx, "unix:"+path, client.WithRegistration(0))
	if err != nil {
		t.Fatal(err)
	}
	if v, err := client.Read[any](ctx, c.Device(helper), "Main.x"); err != nil || v != int64(7) {
		t.Error(v, err)
	}
	shut(t, c)
	_ = s.Close()
	if _, err := s.Register(ctx, "unix:"+path+"x"); err == nil {
		t.Error("no router there")
	}
	if _, err := s.Register(ctx, "unix:"+path); !errors.Is(err, server.ErrClosed) {
		t.Error(err)
	}
	_ = r.Close()
	if err := <-served; !errors.Is(err, server.ErrClosed) {
		t.Error(err)
	}
}

// A frame to pass on that ends in the middle ends the connection, and nobody gets a part
// of it.
func TestForwardHalfFrame(t *testing.T) {
	for name, c := range map[string]struct {
		header func(who, to ams.Addr) ams.Header
		asked  bool // the other one has asked before
	}{
		"request": {func(who, to ams.Addr) ams.Header {
			return ams.Header{Command: adscodec.CmdRead, StateFlags: adscodec.FlagCommand}
		}, false},
		"answer": {func(who, to ams.Addr) ams.Header {
			return ams.Header{Command: adscodec.CmdRead, StateFlags: adscodec.FlagCommand | adscodec.FlagResponse, InvokeID: 1}
		}, true},
		"notification": {func(who, to ams.Addr) ams.Header {
			return ams.Header{Command: adscodec.CmdNotification, StateFlags: adscodec.FlagCommand}
		}, true},
	} {
		withLocal(t, nil, func(t *testing.T, r localRouter) {
			conn := r.conn(t)
			p, s := play(t, conn), play(t, r.conn(t))
			who, to := p.port(0), s.port(helper.Port)
			if c.asked {
				s.send(ams.Header{Source: to, Target: who, Command: adscodec.CmdRead}, nil)
				s.send(ams.Header{Source: to, Target: who, Command: adscodec.CmdAddNotification}, nil)
				p.next()
				p.next()
			}
			h := c.header(who, to)
			h.Source, h.Target, h.Length = who, to, 100
			if _, err := conn.Write(append(h.Append([]byte{0, 0, ams.HeaderLen + 100, 0, 0, 0}), 1, 2, 3)); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			_ = p.Close()
			synctest.Wait()
			for len(s.frames) > 0 {
				if f := <-s.frames; len(f.data) == 3 || f.Length == 100 {
					t.Errorf("%s: %+v", name, f)
				}
			}
			_ = s.Close()
		})
	}
}
