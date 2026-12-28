// SPDX-License-Identifier: MIT

package adsserial

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net/netip"
	"sync"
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

var device = ams.Addr{NetID: deviceID, Port: 851}

// A router with devices of two machines is served on a line as a device is.
func TestRouter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLine()
		r, err := server.NewRouter(server.WithPeer(clientID))
		works(t, "router", err)
		addrs := []ams.Addr{device, {NetID: deviceID, Port: 852}, {NetID: ams.NetID{192, 0, 2, 3, 1, 1}, Port: 851}}
		var devices []*server.Server
		for i, addr := range addrs {
			s, err := server.New(addr)
			works(t, "server", err)
			works(t, "symbol", s.AddSymbol(server.Symbol{Name: "Main.x", Type: "INT", Writable: true, Data: []byte{byte(i + 1), 0}}))
			works(t, "add", r.Add(s))
			devices = append(devices, s)
		}
		ln, err := Listen(t.Context(), l.side(0), Config{}, clientID)
		works(t, "listen", err)
		served := make(chan error, 1)
		go func() { served <- r.Serve(ln) }()
		synctest.Wait()
		c, err := Dial(t.Context(), l.side(1), Config{}, local)
		works(t, "dial", err)
		ctx := t.Context()
		for i, addr := range addrs {
			if v, err := client.Read[int16](ctx, c.Device(addr), "Main.x"); err != nil || v != int16(i+1) {
				t.Errorf("%s: %d, %v", addr, v, err)
			}
		}
		works(t, "write", client.Write(ctx, c.Device(addrs[1]), "Main.x", int16(77)))
		for i, want := range [][]byte{{1, 0}, {77, 0}, {3, 0}} {
			if got, err := devices[i].Value("Main.x"); err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s has %x, want %x", addrs[i], got, want)
			}
		}
		h, err := c.Device(addrs[2]).Open(ctx, "Main.x")
		works(t, "open", err)
		for _, info := range r.Clients() {
			if want := map[bool]int{true: 1}[info.Device == addrs[2]]; info.Handles != want || info.Client != c.LocalAddr() {
				t.Errorf("%+v", info)
			}
		}
		for addr, want := range map[ams.Addr]adscodec.ReturnCode{
			{NetID: deviceID, Port: 853}:                      adscodec.CodeTargetPortNotFound,
			{NetID: ams.NetID{192, 0, 2, 9, 1, 1}, Port: 851}: adscodec.CodeTargetMachineNotFound,
		} {
			if _, err := c.Device(addr).State(ctx); !errors.Is(err, want) {
				t.Errorf("%s: %v, want %v", addr, err, want)
			}
		}
		works(t, "close the handle", h.Close(ctx))
		works(t, "close", c.Close())
		<-c.Done()
		_ = r.Close()
		if err := <-served; !errors.Is(err, server.ErrClosed) {
			t.Error("serve:", err)
		}
		<-r.Done()
		if st := r.Stats(); st.Connections != 0 || st.Memory != 0 || st.Handlers != 0 || st.Malformed != 0 || len(r.Clients()) != 0 {
			t.Errorf("%+v, %+v", st, r.Clients())
		}
	})
}

// A session opens the port again after a frame was lost, and its subscription comes back
// after one gap. The device did not get the lost write. Nothing tells it that the client
// began anew, so it keeps the subscription of before until the client deletes it: that is
// what client.WithPruning is for.
func TestSessionSubscription(t *testing.T) {
	run(t, Config{}, func(t *testing.T, b *bench) {
		s, err := DialSession(t.Context(), b.side(1), Config{}, client.Reconnect{}, local, client.WithPruning())
		works(t, "session", err)
		defer func() { _ = s.Close(); <-s.Done() }()
		var mu sync.Mutex
		var got []int
		_, err = s.Subscribe(t.Context(), device, "Main.x", client.SubscribeRequest{Cycle: 10 * time.Millisecond}, func(u client.Update) {
			mu.Lock()
			defer mu.Unlock()
			if u.Gap != nil {
				if !errors.Is(u.Gap.Reason, client.ErrConnectionLost) {
					t.Error(u.Gap.Reason)
				}
				got = append(got, -1)
				return
			}
			got = append(got, int(u.Sample.Data[0]))
		})
		works(t, "subscribe", err)
		time.Sleep(time.Second)
		set := func(v byte) {
			works(t, "set", b.s.SetValue("Main.x", []byte{v, 0}))
			time.Sleep(time.Second)
			synctest.Wait()
		}
		set(8)
		first, err := s.Client()
		works(t, "client", err)
		b.set(drop(1, cookieData, 1))
		err = first.Device(device).Write(t.Context(), 0x100, 0, nil)
		if !errors.Is(err, ErrNoAcknowledge) || errors.Is(err, client.ErrNotSent) || !errors.Is(err, client.ErrOutcomeUnknown) {
			t.Error("a lost request:", err)
		}
		set(9) // nobody is there to see it
		time.Sleep(time.Minute)
		again, err := s.WaitClient(t.Context())
		works(t, "the next connection", err)
		set(10)
		mu.Lock()
		if want := []int{7, 8, -1, 9, 10}; !equal(got, want) {
			t.Errorf("the handler got %v, want %v", got, want)
		}
		mu.Unlock()
		subscriptions := 0
		for _, info := range b.s.Clients() {
			subscriptions += info.Subscriptions
		}
		st := s.Stats()
		if again == first || st.Connections != 2 || st.Subscriptions != 1 || subscriptions != 1 || b.writes != 0 || b.opened != [2]int{1, 2} {
			t.Errorf("%+v; %d subscriptions at the device, %d writes, the ports were opened %v times", st, subscriptions, b.writes, b.opened)
		}
		// The sample of the change to 10 came twice. The one of before was dropped, and its
		// subscription deleted.
		if st.Total.Pruned != 1 || st.Total.PruneFailed != 0 || st.Total.Unmatched != 1 || st.Total.SamplesLost != 0 {
			t.Errorf("%+v", st.Total)
		}
		works(t, "a write on the new connection", again.Device(device).Write(t.Context(), 0x100, 0, nil))
		if b.writes != 1 {
			t.Error(b.writes, "writes")
		}
	})
}

func equal(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Eight goroutines of a client share the line: each has its place at the device and a
// subscription to it.
func TestConcurrent(t *testing.T) {
	const workers, rounds = 8, 20
	run(t, Config{}, func(t *testing.T, b *bench) {
		works(t, "symbol", b.s.AddSymbol(server.Symbol{Name: "slots", Type: "ARRAY [0..7] OF UDINT", Size: 4 * workers, Writable: true}))
		c, d := b.dial(t, Config{})
		ctx := t.Context()
		var last [workers]atomic.Uint32
		var wg sync.WaitGroup
		for w := range workers {
			wg.Go(func() {
				offset := 4 + 4*uint32(w) // behind Main.x and Main.y
				if _, err := d.Subscribe(ctx, client.SubscribeRequest{Group: server.SymbolGroup, Offset: offset, Length: 4, Cycle: time.Millisecond}, func(sm client.Sample) {
					v := binary.LittleEndian.Uint32(sm.Data)
					if v != 0 && (v>>16 != uint32(w+1) || v < last[w].Load()) {
						t.Errorf("worker %d got the sample %#x after %#x", w, v, last[w].Load())
					}
					last[w].Store(v)
				}); err != nil {
					t.Error(err)
					return
				}
				for n := 1; n <= rounds; n++ {
					v := binary.LittleEndian.AppendUint32(nil, uint32(w+1)<<16|uint32(n))
					if err := d.Write(ctx, server.SymbolGroup, offset, v); err != nil {
						t.Error(err)
						return
					}
					if got, err := d.Read(ctx, server.SymbolGroup, offset, 4); err != nil || !bytes.Equal(got, v) {
						t.Errorf("worker %d read %x after it wrote %x: %v", w, got, v, err)
						return
					}
				}
			})
		}
		wg.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		all, err := b.s.Value("slots")
		works(t, "value", err)
		for w := range workers {
			want := uint32(w+1)<<16 | rounds
			if got := binary.LittleEndian.Uint32(all[4*w:]); got != want || last[w].Load() != want {
				t.Errorf("place %d has %#x, the last sample %#x, want %#x", w, got, last[w].Load(), want)
			}
		}
		for name, want := range map[string][]byte{"Main.x": {7, 0}, "Main.y": {8, 0}} {
			if got, _ := b.s.Value(name); !bytes.Equal(got, want) {
				t.Errorf("%s changed to %x", name, got)
			}
		}
		list := b.s.Clients()
		if st := c.Stats(); len(list) != 1 || list[0].Subscriptions != workers || st.Subscriptions != workers || st.SamplesLost != 0 || st.Unmatched != 0 || st.Malformed != 0 {
			t.Errorf("%+v, %+v", list, st)
		}
		works(t, "shutdown", c.Shutdown(ctx))
		<-c.Done()
		synctest.Wait()
		// A line does not end: the device still has its side of it, and nothing on it.
		list = b.s.Clients()
		if st := b.s.Stats(); len(list) != 1 || list[0].Subscriptions != 0 || list[0].Handles != 0 || list[0].Requests != 0 || st.Memory != 0 || st.Malformed != 0 || b.writes != 0 {
			t.Errorf("after the end of the client: %+v, %+v", list, st)
		}
		before := b.s.Stats().Notifications
		works(t, "a change", b.s.SetValue("slots", bytes.Repeat([]byte{9}, 4*workers)))
		time.Sleep(time.Second)
		if n := b.s.Stats().Notifications - before; n != 0 {
			t.Errorf("%d notifications to a client that said it was going", n)
		}
	})
}

// A caller that gives up while the device works gets no answer and blocks nobody: the
// device carries the write out once, and the line goes on.
func TestCancelled(t *testing.T) {
	run(t, Config{}, func(t *testing.T, b *bench) {
		entered, gate := make(chan struct{}, 1), make(chan struct{})
		var changes atomic.Int32
		works(t, "handler", b.s.HandleChange(0x9100, func(_ context.Context, r server.Request) ([]byte, error) {
			entered <- struct{}{}
			<-gate
			changes.Add(1)
			return nil, b.s.SetValue("Main.x", r.Data)
		}))
		c, d := b.dial(t, Config{})
		ctx, cancel := context.WithCancel(t.Context())
		result := make(chan error, 1)
		go func() { result <- d.Write(ctx, 0x9100, 0, []byte{0x51, 0}) }()
		<-entered
		synctest.Wait()
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) || !errors.Is(err, client.ErrOutcomeUnknown) || errors.Is(err, client.ErrNotSent) {
			t.Error(err)
		}
		if v, err := client.Read[int16](t.Context(), d, "Main.x"); err != nil || v != 7 || b.s.Stats().Handlers != 1 {
			t.Errorf("while the handler runs: %d, %v, %+v", v, err, b.s.Stats())
		}
		gate <- struct{}{}
		synctest.Wait()
		time.Sleep(time.Second) // the answer, and its confirmation
		synctest.Wait()
		if st := c.Stats(); st.Unmatched != 1 || st.Pending != 0 || changes.Load() != 1 || b.s.Stats().Handlers != 0 {
			t.Errorf("%+v, %d changes, %+v", st, changes.Load(), b.s.Stats())
		}
		if v, err := client.Read[int16](t.Context(), d, "Main.x"); err != nil || v != 0x51 {
			t.Errorf("after the handler: %d, %v", v, err)
		}
		ended, stop := context.WithCancel(t.Context())
		stop()
		if err := d.Write(ended, 0x9100, 0, []byte{0x52, 0}); !errors.Is(err, client.ErrNotSent) || len(entered) != 0 {
			t.Error(err)
		}
	})
}

// A router on a line forwards to a device on another network. The device sees the router
// only; what the client holds is at the router, and goes when it asks for that.
func TestForwardingRouter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		far, gateway := ams.Addr{NetID: ams.NetID{198, 51, 100, 5, 1, 1}, Port: 851}, ams.NetID{192, 0, 2, 50, 1, 1}
		d, err := server.New(far, server.WithRoute(gateway, netip.MustParseAddr("192.0.2.50")))
		works(t, "device", err)
		works(t, "symbol", d.AddSymbol(server.Symbol{Name: "Main.x", Type: "INT", Writable: true, Data: []byte{7, 0}}))
		network := pipe.Listen("198.51.100.5:48898")
		atDevice := make(chan error, 1)
		go func() { atDevice <- d.Serve(network) }()
		r, err := server.NewRouter(server.WithPeer(clientID))
		works(t, "router", err)
		works(t, "forward", r.Forward(server.Forwarding{Target: far.NetID, Address: "198.51.100.5", Source: gateway, Dial: network.Dialer("192.0.2.50:5000"),
			Rules: []server.ForwardRule{{Clients: []ams.NetID{clientID}, Ports: []uint16{851}, Access: server.Full}}}))
		l := newLine()
		ln, err := Listen(t.Context(), l.side(0), Config{}, clientID)
		works(t, "listen", err)
		served := make(chan error, 1)
		go func() { served <- r.Serve(ln) }()
		synctest.Wait()
		c, err := Dial(t.Context(), l.side(1), Config{}, local)
		works(t, "dial", err)
		ctx, dev := t.Context(), c.Device(far)
		works(t, "write", client.Write(ctx, dev, "Main.x", int16(77)))
		if got, err := d.Value("Main.x"); err != nil || !bytes.Equal(got, []byte{77, 0}) {
			t.Errorf("the device has %x, %v", got, err)
		}
		var mu sync.Mutex
		var got []int
		sub, err := dev.Subscribe(ctx, client.SubscribeRequest{Group: server.SymbolGroup, Length: 2, Mode: adscodec.TransOnChange, Cycle: 10 * time.Millisecond}, func(s client.Sample) {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, int(binary.LittleEndian.Uint16(s.Data)))
		})
		works(t, "subscribe", err)
		time.Sleep(time.Second)
		works(t, "set", d.SetValue("Main.x", []byte{78, 0}))
		time.Sleep(time.Second)
		mu.Lock()
		if !equal(got, []int{77, 78}) {
			t.Errorf("samples %v", got)
		}
		mu.Unlock()
		if list := d.Clients(); len(list) != 1 || list[0].Client.NetID != gateway || list[0].Subscriptions != 1 {
			t.Errorf("the device sees %+v", list)
		}
		if list := r.Clients(); len(list) != 1 || list[0].Client != c.LocalAddr() || list[0].Subscriptions != 1 || list[0].Device.NetID != far.NetID {
			t.Errorf("the router has %+v", list)
		}
		if _, err := c.Device(ams.Addr{NetID: far.NetID, Port: 852}).State(ctx); !errors.Is(err, adscodec.CodeTargetPortNotFound) {
			t.Error("a port without a rule:", err)
		}
		works(t, "unsubscribe", sub.Unsubscribe(ctx))
		if list := d.Clients(); len(list) != 1 || list[0].Subscriptions != 0 {
			t.Errorf("after Unsubscribe the device has %+v", list)
		}
		works(t, "close", c.Close())
		<-c.Done()
		_ = r.Close()
		if err := <-served; !errors.Is(err, server.ErrClosed) {
			t.Error("serve:", err)
		}
		<-r.Done()
		synctest.Wait()
		if st, at := r.Stats(), d.Stats(); st.Connections != 0 || st.Memory != 0 || st.Malformed != 0 || len(r.Clients()) != 0 || at.Connections != 0 || at.Malformed != 0 || at.Accepted != 1 {
			t.Errorf("%+v, %+v", st, at)
		}
		_ = d.Close()
		<-atDevice
	})
}

// An orderly end on a line, where the device does not see a client go: Shutdown gives back
// the subscriptions of the client, and the device sends nothing more. It keeps the handle,
// which Shutdown does not release, and its side of the line.
func TestShutdown(t *testing.T) {
	run(t, Config{}, func(t *testing.T, b *bench) {
		c, d := b.dial(t, Config{})
		ctx := t.Context()
		h, err := d.Open(ctx, "Main.x")
		works(t, "open", err)
		samples := 0
		_, err = h.Subscribe(ctx, client.SubscribeRequest{Mode: adscodec.TransOnChange, Cycle: 10 * time.Millisecond}, func(client.Sample) { samples++ })
		works(t, "subscribe", err)
		time.Sleep(time.Second)
		synctest.Wait()
		if list := b.s.Clients(); samples != 1 || len(list) != 1 || list[0].Handles != 1 || list[0].Subscriptions != 1 {
			t.Errorf("%d samples, %+v", samples, list)
		}
		works(t, "shutdown", c.Shutdown(ctx))
		<-c.Done()
		// The handle stays: Shutdown does not release handles, and the line does not end.
		if list := b.s.Clients(); len(list) != 1 || list[0].Handles != 1 || list[0].Subscriptions != 0 {
			t.Errorf("after Shutdown the device has %+v", list)
		}
		works(t, "set", b.s.SetValue("Main.x", []byte{9, 0}))
		before := b.s.Stats().Notifications
		time.Sleep(time.Second)
		synctest.Wait()
		if st := b.s.Stats(); st.Notifications != before || st.Memory != 0 || st.Connections != 1 || samples != 1 {
			t.Errorf("after Shutdown: %+v, %d samples", st, samples)
		}
		if _, err := d.State(ctx); !errors.Is(err, client.ErrNotSent) {
			t.Error("a request after Shutdown:", err)
		}
	})
}
