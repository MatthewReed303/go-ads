// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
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

// A router with Secure ADS: two clients with certificates and a program of the machine,
// which needs none, use two devices at the same time. Each write is at its device only,
// the events name the client that the certificate proved, and a client without TLS or
// with the certificate of another gets nowhere and changes nothing.
func TestSecureRouterWithPrograms(t *testing.T) {
	const rounds = 20
	c1, c2, own := testcert.New(t, nil, bubble), testcert.New(t, nil, bubble), testcert.New(t, nil, bubble)
	trusted := secure.Server{Certificate: own.Certificate, NetID: routerID, Peers: []secure.Peer{
		{NetID: clientID, Fingerprints: []secure.Fingerprint{c1.Fingerprint()}}, {NetID: otherID, Fingerprints: []secure.Fingerprint{c2.Fingerprint()}}}}
	as := func(c *testcert.Cert) client.Option {
		return client.WithTLS(secure.Client{Certificate: c.Certificate, Fingerprints: []secure.Fingerprint{own.Fingerprint()}})
	}
	withSite(t, []server.Option{server.WithTLS(trusted)}, func(t *testing.T, s site) {
		clients := []*client.Client{s.remote(t, source, as(c1)), s.remote(t, other, as(c2)), s.register(t, 0)}
		for _, k := range clients {
			defer shut(t, k)
		}
		for i, k := range clients {
			if about, ok := k.Secure(); ok != (i < 2) || ok && (about.Router != routerID || about.Fingerprint != own.Fingerprint()) {
				t.Errorf("%s: %+v, %t", k.LocalAddr(), about, ok)
			}
		}
		ctx := t.Context()
		var wg sync.WaitGroup
		for w := range 12 {
			k := clients[w%3]
			wg.Go(func() {
				for n := 1; n <= rounds; n++ {
					for dev, addr := range []ams.Addr{plc, another} {
						v := binary.LittleEndian.AppendUint32(nil, uint32(w+1)<<24|uint32(dev+1)<<16|uint32(n))
						d := k.Device(addr)
						if err := d.Write(ctx, server.SymbolGroup, slots+4*uint32(w), v); err != nil {
							t.Error(err)
							return
						}
						if got, err := d.Read(ctx, server.SymbolGroup, slots+4*uint32(w), 4); err != nil || !bytes.Equal(got, v) {
							t.Errorf("worker %d at %s read %x after it wrote %x: %v", w, addr, got, v, err)
							return
						}
					}
				}
			})
		}
		wg.Wait()
		synctest.Wait()
		for i, dev := range map[int]int{0: 0, 2: 1} {
			for w := range 12 {
				if got, want := slot(t, s.devices[i], w), uint32(w+1)<<24|uint32(dev+1)<<16|rounds; got != want {
					t.Errorf("%s, place %d: %#x, want %#x", s.devices[i].Addr(), w, got, want)
				}
			}
		}
		if b, _ := s.devices[1].Value("slots"); !bytes.Equal(b, make([]byte, 64)) {
			t.Errorf("the device that nobody wrote to has %x", b)
		}
		done := map[ams.Addr]int{}
		for _, e := range (gateway{routed: s.routed}).all() {
			if e.Kind == server.ChangeDone {
				done[e.Source]++
			}
		}
		for _, k := range clients {
			if n := done[k.LocalAddr()]; n != 4*2*rounds || len(done) != 3 {
				t.Errorf("%d changes of %s in the events, want %d; %d sources", n, k.LocalAddr(), 4*2*rounds, len(done))
			}
		}

		// Nobody else gets in.
		before := s.Stats()
		for name, opts := range map[string][]client.Option{
			"no TLS":                                {client.WithLocalAddr(source)},
			"the certificate of another client":     {client.WithLocalAddr(source), as(c2)},
			"a certificate that the router has not": {client.WithLocalAddr(source), as(testcert.New(t, nil, bubble))},
		} {
			k, err := client.Dial(ctx, "192.0.2.10", append(opts, client.WithDialer(s.ln.Dialer("192.0.2.20:50001")), client.WithRequestTimeout(time.Second))...)
			if err == nil {
				err = k.Device(plc).Write(ctx, server.SymbolGroup, slots, []byte{0xEE, 0xEE, 0xEE, 0xEE})
				shut(t, k)
			}
			if err == nil {
				t.Errorf("%s: a write was carried out", name)
			}
		}
		synctest.Wait()
		if got, want := slot(t, s.devices[0], 0), uint32(1)<<24|1<<16|rounds; got != want {
			t.Errorf("a client that was refused changed the value to %#x", got)
		}
		if after := s.Stats(); after.Connections != 3 || after.Requests != before.Requests {
			t.Errorf("requests of clients that were refused were answered: %+v after %+v", after, before)
		}
	})
}

// Two clients use a device behind a forwarding router and a device of the router itself
// at the same time, eight goroutines each. The connection of one client is lost in the
// middle. The devices have what was confirmed, or the one write that was on its way; the
// other client goes on, and the device on the other machine keeps only its handles, over
// the one connection that the router has to it.
func TestConcurrentThroughForwardingRouter(t *testing.T) {
	const workers, rounds = 16, 30
	atDevice(t, server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}, nil, func(t *testing.T, g gateway, d *server.Server) {
		here := device(t, plc, 1)
		for _, s := range []*server.Server{d, here} {
			if err := s.AddSymbol(server.Symbol{Name: "slots", Type: "ARRAY [0..15] OF UDINT", Size: 64, Writable: true}); err != nil {
				t.Fatal(err)
			}
		}
		join(t, g.routed, here)
		at, err := d.Value("Main.y") // the device of atDevice has two symbols before the slots
		if err != nil || len(at) != 2 {
			t.Fatal(at, err)
		}
		first := map[ams.Addr]uint32{far: 4, plc: 2}
		option, conn := deafen(g.ln.Dialer("192.0.2.21:50000")) // only to have its connection
		stays, leaves := g.dial(t, source), g.dial(t, other, option)
		defer shut(t, stays)
		type place struct {
			mu               sync.Mutex
			confirmed, tried uint32
			notSent          bool
		}
		var places [workers][2]place
		ctx := t.Context()
		var half, all sync.WaitGroup
		for w := range workers {
			k, lost := stays, w%2 == 1
			if lost {
				k = leaves
			}
			half.Add(1)
			all.Go(func() {
				reached := sync.OnceFunc(half.Done)
				defer reached()
				for _, addr := range []ams.Addr{far, plc} {
					if _, err := k.Device(addr).Open(ctx, "Main.x"); err != nil {
						t.Error(err)
						return
					}
				}
				for n := 1; lost || n <= rounds; n++ {
					if n == rounds/2 {
						reached()
					}
					for dev, addr := range []ams.Addr{far, plc} {
						p, v, offset := &places[w][dev], uint32(w+1)<<24|uint32(dev+1)<<16|uint32(n), first[addr]+4*uint32(w)
						p.mu.Lock()
						p.tried = v
						p.mu.Unlock()
						err := k.Device(addr).Write(ctx, server.SymbolGroup, offset, binary.LittleEndian.AppendUint32(nil, v))
						if err != nil {
							p.mu.Lock()
							p.notSent = errors.Is(err, client.ErrNotSent)
							p.mu.Unlock()
							if !lost || !errors.Is(err, client.ErrConnectionLost) || errors.Is(err, client.ErrNotSent) == errors.Is(err, client.ErrOutcomeUnknown) {
								t.Errorf("worker %d at %s: %v", w, addr, err)
							}
							return
						}
						p.mu.Lock()
						p.confirmed = v
						p.mu.Unlock()
						got, err := k.Device(addr).Read(ctx, server.SymbolGroup, offset, 4)
						if err != nil {
							if !lost || !errors.Is(err, client.ErrConnectionLost) {
								t.Errorf("worker %d at %s: %v", w, addr, err)
							}
							return
						}
						if binary.LittleEndian.Uint32(got) != v {
							t.Errorf("worker %d at %s read %#x after it wrote %#x", w, addr, got, v)
						}
					}
				}
			})
		}
		half.Wait()
		_ = conn.Conn.Close() // the network, not the client
		all.Wait()
		<-leaves.Done()
		if err := leaves.Err(); !errors.Is(err, client.ErrConnectionLost) {
			t.Error(err)
		}
		synctest.Wait()
		for dev, s := range []*server.Server{d, here} {
			for w := range workers {
				p, got := &places[w][dev], slot(t, s, w)
				switch {
				case w%2 == 0:
					if want := uint32(w+1)<<24 | uint32(dev+1)<<16 | rounds; got != want {
						t.Errorf("%s, place %d: %#x, want %#x", s.Addr(), w, got, want)
					}
				case p.notSent && got != p.confirmed:
					t.Errorf("%s, place %d: %#x, although the write after %#x was not sent", s.Addr(), w, got, p.confirmed)
				case got != p.confirmed && got != p.tried:
					t.Errorf("%s, place %d: %#x is neither the confirmed %#x nor the last %#x", s.Addr(), w, got, p.confirmed, p.tried)
				}
			}
		}
		handles := 0
		for _, info := range d.Clients() {
			handles += info.Handles
			if info.Client.NetID != gatewayID || info.Subscriptions != 0 {
				t.Errorf("the device has %+v", info)
			}
		}
		atFar, _ := heldAt(g.Clients(), ams.Addr{NetID: far.NetID}, source)
		atHere, _ := heldAt(g.Clients(), plc, source)
		if handles != workers/2 || atFar != workers/2 || atHere != workers/2 || len(g.Clients()) != 2 {
			t.Errorf("%d handles at the device, and the router has %+v", handles, g.Clients())
		}
		if st := d.Stats(); st.Accepted != 1 || st.Connections != 1 || st.Malformed != 0 || g.dials.Load() != 1 || g.count(server.DeviceLost) != 0 {
			t.Errorf("%+v, %d connections made", st, g.dials.Load())
		}
		if st := stays.Stats(); st.Handles != workers || st.Unmatched != 0 || st.Malformed != 0 || stays.Err() != nil {
			t.Errorf("%+v, %v", st, stays.Err())
		}
		if st := g.Stats(); st.Connections != 1 || st.Malformed != 0 {
			t.Errorf("%+v", st)
		}
	})
}

// A router ends while two clients and a program write to its devices and get samples, with
// and without Secure ADS. Each of them loses its connection once. A write that was confirmed
// is at its device; the one that was on its way is there or not, and only when its caller was
// told that nobody knows. Nothing was written after the last one, and the router keeps
// nothing: withSite compares that.
func TestRouterClosesWithTraffic(t *testing.T) {
	c1, c2, own := testcert.New(t, nil, bubble), testcert.New(t, nil, bubble), testcert.New(t, nil, bubble)
	trusted := secure.Server{Certificate: own.Certificate, NetID: routerID, Peers: []secure.Peer{
		{NetID: clientID, Fingerprints: []secure.Fingerprint{c1.Fingerprint()}}, {NetID: otherID, Fingerprints: []secure.Fingerprint{c2.Fingerprint()}}}}
	as := func(c *testcert.Cert) client.Option {
		return client.WithTLS(secure.Client{Certificate: c.Certificate, Fingerprints: []secure.Fingerprint{own.Fingerprint()}})
	}
	for name, withTLS := range map[string]bool{"TCP": false, "TLS": true} {
		t.Run(name, func(t *testing.T) {
			var opts []server.Option
			first, next := []client.Option(nil), []client.Option(nil)
			if withTLS {
				opts, first, next = []server.Option{server.WithTLS(trusted)}, []client.Option{as(c1)}, []client.Option{as(c2)}
			}
			withSite(t, opts, func(t *testing.T, s site) {
				clients := []*client.Client{s.remote(t, source, first...), s.remote(t, other, next...), s.register(t, 0)}
				ctx := t.Context()
				var samples [3]int
				for i, k := range clients {
					if _, err := k.Device(second).Subscribe(ctx, client.SubscribeRequest{Group: server.SymbolGroup, Length: 2, Mode: adscodec.TransOnChange, Cycle: time.Second}, func(client.Sample) { samples[i]++ }); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(2 * time.Second) // the first sample of each
				synctest.Wait()
				const workers, enough = 9, 30
				type end struct {
					confirmed uint32
					err       error
				}
				var ends [workers]end
				reached := make(chan struct{}, workers)
				var wg sync.WaitGroup
				for w := range workers {
					d := clients[w%3].Device([]ams.Addr{plc, another}[w%2])
					wg.Go(func() {
						for n := uint32(1); ; n++ {
							if err := d.Write(ctx, server.SymbolGroup, slots+4*uint32(w), binary.LittleEndian.AppendUint32(nil, n)); err != nil {
								ends[w].err = err
								return
							}
							if ends[w].confirmed = n; n == enough {
								reached <- struct{}{}
							}
						}
					})
				}
				for range workers {
					<-reached
				}
				if list := s.Clients(); len(list) == 0 {
					t.Error("the router knows no clients while they work")
				}
				_ = s.Close()
				wg.Wait()
				synctest.Wait()
				for w, e := range ends {
					sent, unknown := !errors.Is(e.err, client.ErrNotSent), errors.Is(e.err, client.ErrOutcomeUnknown)
					if !errors.Is(e.err, client.ErrConnectionLost) || sent != unknown {
						t.Errorf("worker %d: %v", w, e.err)
					}
					got := slot(t, s.devices[[]int{0, 2}[w%2]], w)
					if got != e.confirmed && (got != e.confirmed+1 || !unknown) {
						t.Errorf("worker %d: the device has %d, %d were confirmed, and then: %v", w, got, e.confirmed, e.err)
					}
				}
				for i, k := range clients {
					<-k.Done()
					err := k.Err()
					// The program is told that the router stops, unless a write of its own failed first.
					if !errors.Is(err, client.ErrConnectionLost) || errors.Is(err, client.ErrRouterStopped) && i != 2 {
						t.Errorf("%s: %v", k.LocalAddr(), err)
					}
					if st := k.Stats(); st.Pending != 0 || st.Subscriptions != 0 || samples[i] != 1 {
						t.Errorf("%s: %+v, %d samples", k.LocalAddr(), st, samples[i])
					}
				}
				for _, d := range s.devices {
					if st := d.Stats(); st.Handlers != 0 || len(d.Clients()) != 0 {
						t.Errorf("%s: %+v, %+v", d.Addr(), st, d.Clients())
					}
				}
				if b, _ := s.devices[1].Value("slots"); !bytes.Equal(b, make([]byte, 64)) {
					t.Errorf("the device that nobody wrote to has %x", b)
				}
			})
		})
	}
}
