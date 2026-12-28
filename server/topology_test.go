// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
)

// slots is where the symbol "slots" of a device of site begins: behind Main.x.
const slots = 2

// site is a router with three devices, a listener for programs on its machine, and
// routes for two clients on other machines.
type site struct {
	localRouter
	devices []*server.Server
}

func withSite(t *testing.T, opts []server.Option, test func(t *testing.T, s site)) {
	t.Helper()
	route(t, append([]server.Option{server.WithRoute(otherID, otherIP)}, opts...), func(t *testing.T, r *routed) {
		s := site{localRouter: localRouter{r, pipe.Listen("127.0.0.1:48898")}}
		for i, addr := range []ams.Addr{plc, second, another} {
			d := device(t, addr, byte(i+1))
			if err := d.AddSymbol(server.Symbol{Name: "slots", Type: "ARRAY [0..15] OF UDINT", Size: 64, Writable: true}); err != nil {
				t.Fatal(err)
			}
			s.devices = append(s.devices, d)
		}
		join(t, r, s.devices...)
		served := make(chan error, 1)
		go func() { served <- r.ServeLocal(s.local, plc.NetID) }()
		test(t, s)
		_ = r.Close()
		if err := <-served; !errors.Is(err, server.ErrClosed) {
			t.Error(err)
		}
		if err := r.Wait(context.Background()); err != nil {
			t.Error(err)
		}
		if st := r.Stats(); st.Memory != 0 || st.Connections != 0 || st.Handlers != 0 {
			t.Errorf("the router did not release: %+v", st)
		}
		if list := r.Clients(); len(list) != 0 {
			t.Errorf("clients after the end of the router: %+v", list)
		}
	})
}

// remote is a client on another machine, with the address as.
func (s site) remote(t *testing.T, as ams.Addr, opts ...client.Option) *client.Client {
	t.Helper()
	ip := netip.AddrFrom4([4]byte(as.NetID[:4]))
	c, err := client.Dial(t.Context(), "192.0.2.10", append([]client.Option{client.WithLocalAddr(as), client.WithDialer(s.ln.Dialer(ip.String() + ":50000"))}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// heldAt is what the client with that address has at a device, on all connections: a
// router keeps that for its devices.
func heldAt(list []server.ClientInfo, device, who ams.Addr) (handles, subscriptions int) {
	for _, c := range list {
		if c.Client == who && c.Device == device {
			handles, subscriptions = handles+c.Handles, subscriptions+c.Subscriptions
		}
	}
	return handles, subscriptions
}

// slot is the value at a place of the symbol "slots".
func slot(t *testing.T, d *server.Server, n int) uint32 {
	t.Helper()
	b, err := d.Value("slots")
	if err != nil || len(b) != 64 {
		t.Fatal(len(b), err)
	}
	return binary.LittleEndian.Uint32(b[4*n:])
}

// Two programs of the machine and two clients with a route use three devices at the same
// time, each of 16 goroutines at a place of its own. Two of the clients close in the
// middle of their requests. Every device has what its users wrote, the clients that stay
// hold what they opened, and nothing of those that left is kept.
func TestManyClientsManyDevices(t *testing.T) {
	const workers, rounds = 16, 40
	withSite(t, nil, func(t *testing.T, s site) {
		clients := []*client.Client{s.register(t, 0), s.register(t, 0), s.remote(t, source), s.remote(t, other)}
		leaves := func(c int) bool { return c%2 == 1 } // one program and one client with a route
		for c, k := range clients {
			if !leaves(c) {
				defer shut(t, k)
			}
		}
		// value says who wrote it where: no two writes of the test are the same.
		value := func(worker, dev, n int) uint32 { return uint32(worker+1)<<24 | uint32(dev+1)<<16 | uint32(n) }
		type place struct {
			mu        sync.Mutex
			confirmed uint32 // the last write that the device confirmed
			tried     uint32 // the last one that was sent, or may have been
			notSent   bool   // the last write failed, and was not sent
			samples   []uint32
		}
		var places [workers][3]place
		ctx := t.Context()
		var half, all sync.WaitGroup
		for w := range workers {
			c := w % len(clients)
			half.Add(1)
			all.Go(func() {
				reached := sync.OnceFunc(half.Done)
				defer reached()
				for dev, addr := range []ams.Addr{plc, second, another} {
					d, p := clients[c].Device(addr), &places[w][dev]
					if _, err := d.Open(ctx, "Main.x"); err != nil {
						t.Error(err)
						return
					}
					_, err := d.Subscribe(ctx, client.SubscribeRequest{Group: server.SymbolGroup, Offset: slots + 4*uint32(w), Length: 4, Cycle: time.Millisecond}, func(sm client.Sample) {
						p.mu.Lock()
						defer p.mu.Unlock()
						p.samples = append(p.samples, binary.LittleEndian.Uint32(sm.Data))
					})
					if err != nil {
						t.Error(err)
						return
					}
				}
				for n := 1; leaves(c) || n <= rounds; n++ {
					if n == rounds/2 {
						reached()
					}
					for dev, addr := range []ams.Addr{plc, second, another} {
						d, p, v := clients[c].Device(addr), &places[w][dev], value(w, dev, n)
						p.mu.Lock()
						p.tried = v
						p.mu.Unlock()
						err := d.Write(ctx, server.SymbolGroup, slots+4*uint32(w), binary.LittleEndian.AppendUint32(nil, v))
						if err != nil {
							p.mu.Lock()
							p.notSent = errors.Is(err, client.ErrNotSent)
							p.mu.Unlock()
							if !leaves(c) || !errors.Is(err, client.ErrClosed) || errors.Is(err, client.ErrNotSent) == errors.Is(err, client.ErrOutcomeUnknown) {
								t.Errorf("worker %d at %s: %v", w, addr, err)
							}
							return
						}
						p.mu.Lock()
						p.confirmed = v
						p.mu.Unlock()
						got, err := d.Read(ctx, server.SymbolGroup, slots+4*uint32(w), 4)
						if err != nil {
							if !leaves(c) || !errors.Is(err, client.ErrClosed) {
								t.Errorf("worker %d at %s: %v", w, addr, err)
							}
							return
						}
						if binary.LittleEndian.Uint32(got) != v {
							t.Errorf("worker %d at %s read %#x after it wrote %#x", w, addr, got, v)
						}
						time.Sleep(time.Millisecond) // the device looks at the value in between
					}
				}
			})
		}
		half.Wait()
		for c, k := range clients {
			if leaves(c) {
				if err := k.Close(); err != nil {
					t.Error(err)
				}
				<-k.Done()
			}
		}
		all.Wait()
		time.Sleep(time.Second)
		synctest.Wait()

		for dev, d := range s.devices {
			for w := range workers {
				p, got := &places[w][dev], slot(t, d, w)
				switch {
				case !leaves(w % len(clients)):
					if want := value(w, dev, rounds); got != want || p.confirmed != want {
						t.Errorf("%s, place %d: %#x, want %#x", d.Addr(), w, got, want)
					}
					if last := p.samples[len(p.samples)-1]; last != got {
						t.Errorf("%s, place %d: the last sample is %#x, the value %#x", d.Addr(), w, last, got)
					}
				case p.notSent && got != p.confirmed:
					t.Errorf("%s, place %d: %#x, although the write after %#x was not sent", d.Addr(), w, got, p.confirmed)
				case got != p.confirmed && got != p.tried:
					t.Errorf("%s, place %d: %#x is neither the confirmed %#x nor the last %#x", d.Addr(), w, got, p.confirmed, p.tried)
				}
				// No sample is of another place or device, and none goes back.
				before := uint32(0)
				for _, v := range p.samples {
					if v != 0 && (v>>16 != value(w, dev, 0)>>16 || v < before) {
						t.Errorf("%s, place %d: sample %#x after %#x", d.Addr(), w, v, before)
					}
					before = v
				}
			}
			if v, err := d.Value("Main.x"); err != nil || v[0] != byte(dev+1) {
				t.Errorf("%s: Main.x is %x, %v", d.Addr(), v, err)
			}
			for c, k := range clients {
				h, n := heldAt(s.Clients(), d.Addr(), k.LocalAddr())
				if want := map[bool]int{false: workers / len(clients)}[leaves(c)]; h != want || n != want {
					t.Errorf("%s holds %d handles and %d subscriptions at %s, want %d", k.LocalAddr(), h, n, d.Addr(), want)
				}
			}
		}
		for c, k := range clients {
			st, want := k.Stats(), 3*workers/len(clients)
			if !leaves(c) && (st.Subscriptions != want || st.Handles != want || st.SamplesLost != 0 || st.Malformed != 0 || st.Unmatched != 0 || k.Err() != nil) {
				t.Errorf("%s: %+v, %v", k.LocalAddr(), st, k.Err())
			}
		}
		if st := s.Stats(); st.Connections != 2 || st.Malformed != 0 || st.Unrouted != 0 || st.Handlers != 0 {
			t.Errorf("the router: %+v", st)
		}
		if got := fmt.Sprint(s.Devices()); got != fmt.Sprint([]ams.Addr{plc, second, another}) {
			t.Error(got)
		}
	})
}
