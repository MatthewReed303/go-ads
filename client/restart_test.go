// SPDX-License-Identifier: MIT

package client_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// system is the system service of a device whose starts a test counts.
type system struct {
	*server.Server
	mu    sync.Mutex
	state adscodec.SystemState
	err   error         // instead of the state
	hang  bool          // no answer about the state
	slow  chan struct{} // a read of group 0x1234 waits for it
	asked []adscodec.State
	reset func() // what a request to restart does
}

func (y *system) set(change func(*adscodec.SystemState)) {
	y.mu.Lock()
	defer y.mu.Unlock()
	change(&y.state)
}

// addSystem adds a device to the plant, with a system service.
func (p *plant) addSystem(t *testing.T, id ams.NetID, state adscodec.SystemState) *system {
	t.Helper()
	s, err := server.New(ams.Addr{NetID: id, Port: adscodec.PortSystemService}, server.WithHandlerTimeout(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	y := &system{Server: s, state: state, slow: make(chan struct{})}
	s.HandleControl(func(_ context.Context, r server.Request) ([]byte, error) {
		y.mu.Lock()
		y.asked = append(y.asked, r.ADSState)
		reset := y.reset
		y.mu.Unlock()
		if reset != nil {
			reset()
		}
		return nil, nil
	})
	if err := errors.Join(s.HandleRead(adscodec.GroupSystemState, func(ctx context.Context, _ server.Request) ([]byte, error) {
		y.mu.Lock()
		state, err, hang := y.state, y.err, y.hang
		y.mu.Unlock()
		if hang {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return state.Append(nil), err
	}), s.HandleRead(0x1234, func(context.Context, server.Request) ([]byte, error) { <-y.slow; return []byte{1}, nil }), p.Add(s)); err != nil {
		t.Fatal(err)
	}
	return y
}

func started(index uint16, count int) adscodec.SystemState {
	return adscodec.SystemState{DeviceState: adscodec.DeviceState{ADS: adscodec.StateRun}, RestartIndex: index, Flags: adscodec.SystemFlags(count << 8)}
}

func (r *restarts) add(e client.Restart) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = append(r.list, e)
}

type restarts struct {
	mu   sync.Mutex
	list []client.Restart
}

func (r *restarts) count() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.list) }

// refused checks that something of an earlier generation is refused before it is sent.
func refused(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, client.ErrRestarted) || !errors.Is(err, client.ErrNotSent) || errors.Is(err, client.ErrOutcomeUnknown) {
		t.Errorf("%s: %v", what, err)
	}
}

var otherAddr = ams.Addr{NetID: ams.NetID{192, 0, 2, 11, 1, 1}, Port: 851}

func TestWatchRestarts(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		ctx := t.Context()
		y := p.addSystem(t, plcAddr.NetID, started(3, 0))
		p.addSystem(t, otherAddr.NetID, started(9, 9))
		other, err := server.New(otherAddr)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(other.AddSymbol(server.Symbol{Name: "Main.x", Type: "INT", Data: []byte{4, 0}}), p.Add(other)); err != nil {
			t.Fatal(err)
		}
		var seen restarts
		w, err := s.WatchRestarts(ctx, plcAddr.NetID, 0, seen.add)
		if err != nil {
			t.Fatal(err)
		}
		c, err := s.Client()
		if err != nil {
			t.Fatal(err)
		}
		var got record
		subscribe(t, s, got.add)

		d := c.Device(plcAddr)
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		open := func(d *client.Device) *client.Handle {
			t.Helper()
			h, err := d.Open(ctx, "Main.x")
			if err != nil {
				t.Fatal(err)
			}
			return h
		}
		h, h2, h3, others := open(d), open(d), open(d), open(c.Device(otherAddr))
		v, err := client.Open[int16](ctx, types, "Main.x")
		if err != nil {
			t.Fatal(err)
		}
		plain, err := h.Subscribe(ctx, client.SubscribeRequest{}, func(client.Sample) {})
		if err != nil {
			t.Fatal(err)
		}
		waits := make(chan error, 1)
		go func() {
			_, err := c.SystemService(plcAddr.NetID).Device().Read(ctx, 0x1234, 0, 1)
			waits <- err
		}()
		time.Sleep(2500 * time.Millisecond) // between two looks
		if seen.count() != 0 {
			t.Error("a restart that was none")
		}

		y.set(func(s *adscodec.SystemState) { s.RestartIndex++ })
		released := p.released.Load()
		time.Sleep(3 * time.Second)
		if seen.count() != 1 || seen.list[0].Device != plcAddr.NetID || seen.list[0].Before.RestartIndex != 3 || seen.list[0].After.RestartIndex != 4 {
			t.Errorf("%+v", seen.list)
		}
		if err := <-waits; !errors.Is(err, client.ErrRestarted) || !errors.Is(err, client.ErrOutcomeUnknown) || errors.Is(err, client.ErrNotSent) {
			t.Errorf("on its way: %v", err)
		}
		close(y.slow) // the late answer belongs to nobody
		time.Sleep(time.Second)
		if c.Err() != nil {
			t.Fatal(c.Err())
		}

		_, err = h.Read(ctx)
		refused(t, "read", err)
		refused(t, "write", h.Write(ctx, []byte{9, 0}))
		_, err = h.Subscribe(ctx, client.SubscribeRequest{}, func(client.Sample) {})
		refused(t, "subscribe", err)
		_, err = d.SumReadHandles(ctx, []*client.Handle{h, h2})
		refused(t, "sum read", err)
		_, err = d.SumWriteHandles(ctx, []client.HandleWrite{{Handle: h, Data: []byte{9, 0}}})
		refused(t, "sum write", err)
		_, err = v.Read(ctx)
		refused(t, "variable", err)
		refused(t, "write a variable", v.Write(ctx, 9))
		refused(t, "write variables", client.WriteAll(ctx, v.With(9)))
		refused(t, "types", types.Check(ctx))
		if !errors.Is(types.Check(ctx), client.ErrStaleTypes) {
			t.Error(types.Check(ctx))
		}
		if <-plain.Done(); !errors.Is(plain.Err(), client.ErrRestarted) {
			t.Error(plain.Err())
		}
		// Closing succeeds, and tells the device nothing: the number can be another's.
		results, err := d.SumClose(ctx, []*client.Handle{h2, h3})
		if err != nil || len(results) != 2 || errors.Join(results[0].Err(), results[1].Err(), h.Close(ctx), v.Close(ctx), plain.Unsubscribe(ctx)) != nil {
			t.Error(results, err)
		}
		if n := p.released.Load(); n != released {
			t.Errorf("%d handles released at the device", n-released)
		}
		got.want(t, "1 gap 1")
		if gaps := got.interrupted(); len(gaps) != 1 || !errors.Is(gaps[0].Reason, client.ErrRestarted) {
			t.Errorf("%+v", gaps)
		}
		set(t, p.plc, 5)
		got.want(t, "1 gap 1 5")

		// The other device behind the router has nothing to do with it.
		if b, err := others.Read(ctx); err != nil || b[0] != 4 {
			t.Error(b, err)
		}
		if err := others.Close(ctx); err != nil {
			t.Error(err)
		}
		// What is opened now is good.
		h = open(d)
		if b, err := h.Read(ctx); err != nil || b[0] != 5 {
			t.Error(b, err)
		}
		if err := h.Close(ctx); err != nil {
			t.Error(err)
		}

		w.Stop()
		<-w.Done()
		y.set(func(s *adscodec.SystemState) { s.RestartIndex++ })
		time.Sleep(5 * time.Second)
		if seen.count() != 1 {
			t.Error("a watch that was stopped goes on")
		}
	})
}

// A restart that breaks the connection too is told about, once.
func TestWatchRestartsOverConnections(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		y := p.addSystem(t, plcAddr.NetID, started(0, 15))
		var seen restarts
		w, err := s.WatchRestarts(t.Context(), plcAddr.NetID, time.Second, seen.add)
		if err != nil {
			t.Fatal(err)
		}
		y.set(func(s *adscodec.SystemState) { *s = started(0, 1) }) // the count begins again
		p.cut(nil)
		time.Sleep(5 * time.Second)
		if seen.count() != 1 || seen.list[0].After.Flags.Starts() != 1 {
			t.Errorf("%+v", seen.list)
		}
		// An error of the device is no restart, and does not end the watch.
		y.mu.Lock()
		y.err = adscodec.CodeBusy
		y.mu.Unlock()
		time.Sleep(3 * time.Second)
		y.mu.Lock()
		y.err, y.state = nil, started(0, 2)
		y.mu.Unlock()
		time.Sleep(3 * time.Second)
		if seen.count() != 2 {
			t.Errorf("%+v", seen.list)
		}
		_ = s.Close()
		<-w.Done()
	})
}

// A connection over which nothing comes any more is given up by the watch, and one
// over which something else comes is not.
func TestWatchRestartsSilent(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		y := p.addSystem(t, plcAddr.NetID, started(1, 0))
		w, err := s.WatchRestarts(t.Context(), plcAddr.NetID, time.Second, nil)
		if err != nil {
			t.Fatal(err)
		}
		c, err := s.Client()
		if err != nil {
			t.Fatal(err)
		}
		y.mu.Lock()
		y.hang = true
		y.mu.Unlock()
		for range 10 {
			time.Sleep(time.Second)
			if _, err := c.Device(plcAddr).State(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if c.Err() != nil {
			t.Error(c.Err())
		}
		time.Sleep(15 * time.Second)
		if !errors.Is(c.Err(), client.ErrConnectionLost) {
			t.Errorf("a silent connection is kept: %v", c.Err())
		}
		w.Stop()
		<-w.Done()
	})
}

func TestWatchRestartsRefuses(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		ctx, id := t.Context(), plcAddr.NetID
		if _, err := s.WatchRestarts(ctx, id, time.Second, nil); err == nil {
			t.Error("a device without a system service")
		}
		y := p.addSystem(t, id, started(0, 0))
		if _, err := s.WatchRestarts(ctx, id, time.Second, nil); !errors.Is(err, client.ErrNoRestartCounter) {
			t.Error(err)
		}
		if _, err := s.WatchRestarts(ctx, id, -1, nil); !errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
		if _, err := s.Restart(ctx, id, false); !errors.Is(err, client.ErrNoRestartCounter) || !errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
		y.err = adscodec.CodeBusy
		if _, err := s.Restart(ctx, id, false); !errors.Is(err, adscodec.CodeBusy) || !errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
		if len(y.asked) != 0 {
			t.Errorf("asked for %v", y.asked)
		}
		_ = s.Close()
		if _, err := s.WatchRestarts(ctx, id, time.Second, nil); !errors.Is(err, client.ErrClosed) {
			t.Error(err)
		}
		if _, err := s.Restart(ctx, id, false); !errors.Is(err, client.ErrClosed) {
			t.Error(err)
		}
	})
}

// The session ends while the first look is on its way.
func TestWatchRestartsShutdown(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		p.addSystem(t, plcAddr.NetID, started(1, 0))
		p.delay.Store(int64(100 * time.Millisecond))
		watched := make(chan error, 1)
		go func() {
			_, err := s.WatchRestarts(t.Context(), plcAddr.NetID, 0, nil)
			watched <- err
		}()
		time.Sleep(time.Millisecond)
		if err := s.Shutdown(t.Context()); err != nil {
			t.Error(err)
		}
		if err := <-watched; !errors.Is(err, client.ErrClosed) {
			t.Error(err)
		}
	})
}

func TestRestart(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		ctx, id := t.Context(), plcAddr.NetID
		y := p.addSystem(t, id, started(1, 0))
		// It answers no more, breaks the connection, starts, and is in the mode later.
		y.reset = func() {
			go func() {
				p.cut(errRefused)
				y.set(func(s *adscodec.SystemState) { *s = started(2, 0); s.ADS = adscodec.StateInit })
				time.Sleep(3 * time.Second)
				p.set(nil, false)
				time.Sleep(20 * time.Second)
				y.set(func(s *adscodec.SystemState) { s.ADS = adscodec.StateConfig })
			}()
		}
		c, err := s.Client()
		if err != nil {
			t.Fatal(err)
		}
		if now, err := s.Restart(ctx, id, true); err != nil || now.RestartIndex != 2 || now.ADS != adscodec.StateConfig {
			t.Errorf("%+v %v", now, err)
		}
		if c.Err() == nil {
			t.Error("the connection was not cut")
		}
		if len(y.asked) != 1 || y.asked[0] != adscodec.StateReconfig {
			t.Errorf("asked for %v", y.asked)
		}

		// It is in config mode and stays there.
		y.mu.Lock()
		y.asked, y.reset = nil, func() { y.set(func(s *adscodec.SystemState) { s.RestartIndex++ }) }
		y.mu.Unlock()
		short, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if _, err := s.Restart(short, id, false); !errors.Is(err, client.ErrOutcomeUnknown) || !errors.Is(err, client.ErrTimeout) {
			t.Error(err)
		}
		// It takes the request, and nothing happens.
		y.mu.Lock()
		y.reset = nil
		y.mu.Unlock()
		short, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if _, err := s.Restart(short, id, true); !errors.Is(err, client.ErrOutcomeUnknown) {
			t.Error(err)
		}
		if len(y.asked) != 2 {
			t.Errorf("asked for %v", y.asked)
		}
		// The session ends meanwhile.
		time.AfterFunc(2*time.Second, func() { _ = s.Close() })
		if _, err := s.Restart(ctx, id, true); !errors.Is(err, client.ErrOutcomeUnknown) || !errors.Is(err, client.ErrClosed) {
			t.Error(err)
		}
	})
}

func TestRestartRefused(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		y := p.addSystem(t, plcAddr.NetID, started(1, 0))
		y.HandleControl(nil)
		if _, err := s.Restart(t.Context(), plcAddr.NetID, false); err == nil || errors.Is(err, client.ErrOutcomeUnknown) {
			t.Error(err)
		}
	})
}

// A watch that waits for a connection ends when it is stopped.
func TestWatchRestartsWithoutConnection(t *testing.T) {
	session(t, counter, func(t *testing.T, p *plant, s *client.Session) {
		p.addSystem(t, plcAddr.NetID, started(1, 0))
		w, err := s.WatchRestarts(t.Context(), plcAddr.NetID, time.Second, nil)
		if err != nil {
			t.Fatal(err)
		}
		p.cut(errors.New("no route to host"))
		time.Sleep(3 * time.Second)
		w.Stop()
		<-w.Done()
	})
}
