// SPDX-License-Identifier: MIT

package e2e

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

var loopback = netip.MustParseAddr("127.0.0.1")

// listen returns a listener on loopback TCP that ends with the test.
func listen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

// served is a device with the variable Main.x on loopback TCP.
func served(t *testing.T, addr ams.Addr, opts ...server.Option) (*server.Server, string) {
	t.Helper()
	s, err := server.New(addr, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSymbol(server.Symbol{Name: "Main.x", Type: "INT", Writable: true, Data: []byte{7, 0}}); err != nil {
		t.Fatal(err)
	}
	ln := listen(t)
	done := make(chan error, 1)
	go func() { done <- s.Serve(ln) }()
	t.Cleanup(func() {
		_ = s.Close()
		if err := <-done; !errors.Is(err, server.ErrClosed) {
			t.Error(err)
		}
		<-s.Done()
		if st := s.Stats(); st.Connections != 0 || st.Memory != 0 || st.Handlers != 0 {
			t.Errorf("the device did not release: %+v", st)
		}
	})
	return s, ln.Addr().String()
}

func closing(t *testing.T, c *client.Client) *client.Client {
	t.Helper()
	t.Cleanup(func() { _ = c.Close(); <-c.Done() })
	return c
}

// Secure ADS over TCP of the kernel: the handshake with fingerprints and with a CA, records
// larger than a segment, and what both ends know afterwards.
func TestSecure(t *testing.T) {
	me := local(0)
	for name, shared := range map[string]bool{"fingerprints": false, "shared CA": true} {
		t.Run(name, func(t *testing.T) {
			leakcheck.Check(t)
			var mine secure.Client
			var its secure.Server
			if shared {
				ca := testcert.New(t, nil, testcert.Authority())
				c, s := testcert.New(t, ca, testcert.DNS("client")), testcert.New(t, ca, testcert.IP("127.0.0.1"))
				mine = secure.Client{Certificate: c.Certificate, Roots: ca.Pool()}
				its = secure.Server{Certificate: s.Certificate, NetID: plc.NetID, Roots: ca.Pool(), Peers: []secure.Peer{{NetID: me.NetID, Name: "client"}}}
			} else {
				c, s := testcert.New(t, nil), testcert.New(t, nil)
				mine = secure.Client{Certificate: c.Certificate, Fingerprints: []secure.Fingerprint{s.Fingerprint()}}
				its = secure.Server{Certificate: s.Certificate, NetID: plc.NetID, Peers: []secure.Peer{{NetID: me.NetID, Fingerprints: []secure.Fingerprint{c.Fingerprint()}}}}
			}
			var accepted []server.Event
			var mu sync.Mutex
			s, address := served(t, plc, server.WithRoute(me.NetID, loopback), server.WithTLS(its), server.WithEvents(func(e server.Event) {
				mu.Lock()
				defer mu.Unlock()
				if e.Kind == server.ConnectionAccepted || e.Kind == server.ConnectionRefused {
					accepted = append(accepted, e)
				}
			}))
			const size = 300_000
			if err := s.AddSymbol(server.Symbol{Name: "big", Type: "BLOB", Size: size, Writable: true}); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			c, err := client.Dial(ctx, address, client.WithLocalAddr(me), client.WithTLS(mine))
			if err != nil {
				t.Fatal(err)
			}
			closing(t, c)
			about, ok := c.Secure()
			if !ok || about.Version != tls.VersionTLS13 || about.Router != plc.NetID {
				t.Errorf("%+v, %t", about, ok)
			}
			d := c.Device(plc)
			if err := client.Write(ctx, d, "Main.x", int16(-1234)); err != nil {
				t.Fatal(err)
			}
			if got, err := s.Value("Main.x"); err != nil || !bytes.Equal(got, []byte{0x2E, 0xFB}) {
				t.Errorf("the device has %x, %v", got, err)
			}
			big := bytes.Repeat([]byte("0123456789abcdef"), size/16)
			h, err := d.Open(ctx, "big")
			if err != nil {
				t.Fatal(err)
			}
			if err := h.Write(ctx, big); err != nil {
				t.Fatal(err)
			}
			if got, err := s.Value("big"); err != nil || !bytes.Equal(got, big) {
				t.Errorf("the device has %d bytes of the large value, %v", len(got), err)
			}
			if got, err := h.Read(ctx); err != nil || !bytes.Equal(got, big) {
				t.Errorf("%d bytes read back, %v", len(got), err)
			}
			_, err = d.Read(ctx, 0x7777, 0, 1)
			if !errors.Is(err, adscodec.CodeInvalidIndexGroup) {
				t.Error(err)
			}
			if list := s.Clients(); len(list) != 1 || list[0].Client != me || list[0].Handles != 1 || list[0].Remote.Addr() != loopback {
				t.Errorf("%+v", list)
			}

			// Without TLS, and with a certificate that the device does not know: nothing.
			for what, opts := range map[string][]client.Option{
				"no TLS":              {},
				"another certificate": {client.WithTLS(secure.Client{Certificate: testcert.New(t, nil).Certificate, Roots: mine.Roots, Fingerprints: mine.Fingerprints})},
			} {
				k, err := client.Dial(ctx, address, append(opts, client.WithLocalAddr(me), client.WithRequestTimeout(2*time.Second))...)
				if err == nil {
					closing(t, k)
					err = client.Write(ctx, k.Device(plc), "Main.x", int16(1))
				}
				if err == nil {
					t.Errorf("%s: a write was carried out", what)
				}
			}
			if got, _ := s.Value("Main.x"); !bytes.Equal(got, []byte{0x2E, 0xFB}) {
				t.Errorf("a client that was refused changed the value to %x", got)
			}
			eventually(t, "the end of the refused connections", func() bool { return s.Stats().Connections == 1 })
			if st := s.Stats(); st.Accepted != 1 {
				t.Errorf("%+v", st)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(accepted) == 0 || accepted[0].Kind != server.ConnectionAccepted || accepted[0].Source.NetID != me.NetID && accepted[0].Remote.Addr() != loopback {
				t.Errorf("%+v", accepted)
			}
		})
	}
}

// A client reaches a device on another listener through a router that forwards, also with
// TLS on both ways. The device sees the router only, and one connection.
func TestForwardingRouter(t *testing.T) {
	for _, withTLS := range []bool{false, true} {
		name := map[bool]string{false: "TCP", true: "TLS"}[withTLS]
		t.Run(name, func(t *testing.T) {
			leakcheck.Check(t)
			me, gatewayID := local(0), ams.NetID{192, 0, 2, 50, 1, 1}
			far := ams.Addr{NetID: ams.NetID{198, 51, 100, 5, 1, 1}, Port: 851}
			deviceOpts := []server.Option{server.WithRoute(gatewayID, loopback)}
			routerOpts := []server.Option{server.WithRoute(me.NetID, loopback)}
			clientOpts := []client.Option{client.WithLocalAddr(me)}
			f := server.Forwarding{Target: far.NetID, Source: gatewayID, Rules: []server.ForwardRule{{Clients: []ams.NetID{me.NetID}, Ports: []uint16{far.Port}, Access: server.Full}}}
			if withTLS {
				mine, routers, devices := testcert.New(t, nil), testcert.New(t, nil), testcert.New(t, nil)
				deviceOpts = append(deviceOpts, server.WithTLS(secure.Server{Certificate: devices.Certificate, NetID: far.NetID, Peers: []secure.Peer{{NetID: gatewayID, Fingerprints: []secure.Fingerprint{routers.Fingerprint()}}}}))
				f.TLS = &secure.Client{Certificate: routers.Certificate, Fingerprints: []secure.Fingerprint{devices.Fingerprint()}}
				routerOpts = append(routerOpts, server.WithTLS(secure.Server{Certificate: routers.Certificate, NetID: gatewayID, Peers: []secure.Peer{{NetID: me.NetID, Fingerprints: []secure.Fingerprint{mine.Fingerprint()}}}}))
				clientOpts = append(clientOpts, client.WithTLS(secure.Client{Certificate: mine.Certificate, Fingerprints: []secure.Fingerprint{routers.Fingerprint()}}))
			}
			d, address := served(t, far, deviceOpts...)
			f.Address = address
			r, err := server.NewRouter(routerOpts...)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.Forward(f); err != nil {
				t.Fatal(err)
			}
			ln := listen(t)
			done := make(chan error, 1)
			go func() { done <- r.Serve(ln) }()
			t.Cleanup(func() {
				_ = r.Close()
				if err := <-done; !errors.Is(err, server.ErrClosed) {
					t.Error(err)
				}
				<-r.Done()
				if st := r.Stats(); st.Connections != 0 || st.Memory != 0 {
					t.Errorf("the router did not release: %+v", st)
				}
			})
			ctx := t.Context()
			c, err := client.Dial(ctx, ln.Addr().String(), clientOpts...)
			if err != nil {
				t.Fatal(err)
			}
			closing(t, c)
			dev := c.Device(far)
			if err := client.Write(ctx, dev, "Main.x", int16(77)); err != nil {
				t.Fatal(err)
			}
			if got, err := d.Value("Main.x"); err != nil || !bytes.Equal(got, []byte{77, 0}) {
				t.Errorf("the device has %x, %v", got, err)
			}
			samples := make(chan int16, 16)
			sub, err := dev.Subscribe(ctx, client.SubscribeRequest{Group: server.SymbolGroup, Length: 2, Cycle: time.Millisecond}, func(s client.Sample) {
				samples <- int16(s.Data[0]) | int16(s.Data[1])<<8
			})
			if err != nil {
				t.Fatal(err)
			}
			next := func(want int16) {
				t.Helper()
				select {
				case v := <-samples:
					if v != want {
						t.Errorf("a sample with %d, want %d", v, want)
					}
				case <-time.After(30 * time.Second):
					t.Fatalf("no sample with %d", want)
				}
			}
			next(77)
			if err := d.SetValue("Main.x", []byte{78, 0}); err != nil {
				t.Fatal(err)
			}
			next(78)
			list := d.Clients()
			if len(list) != 1 || list[0].Client.NetID != gatewayID || list[0].Subscriptions != 1 || d.Stats().Accepted != 1 {
				t.Errorf("the device sees %+v", list)
			}
			if at := r.Clients(); len(at) != 1 || at[0].Client != me || at[0].Subscriptions != 1 || at[0].Device.NetID != far.NetID {
				t.Errorf("the router has %+v", at)
			}
			if _, err := c.Device(ams.Addr{NetID: far.NetID, Port: 852}).State(ctx); !errors.Is(err, adscodec.CodeTargetPortNotFound) {
				t.Error("a port without a rule:", err)
			}
			if err := sub.Unsubscribe(ctx); err != nil {
				t.Error(err)
			}
			if list := d.Clients(); len(list) != 1 || list[0].Subscriptions != 0 {
				t.Errorf("after Unsubscribe the device has %+v", list)
			}
			// The client goes: the device has nothing of it any more, and keeps its connection.
			_ = c.Close()
			<-c.Done()
			eventually(t, "the end of the client at the router", func() bool { return r.Stats().Connections == 0 && len(r.Clients()) == 0 })
			if st := d.Stats(); st.Malformed != 0 || st.Connections != 1 {
				t.Errorf("%+v", st)
			}
		})
	}
}

// relay passes TCP connections on to a device, and can reset them.
type relay struct {
	ln     net.Listener
	target string
	mu     sync.Mutex
	conns  []*net.TCPConn
	over   bool
	wg     sync.WaitGroup
}

func startRelay(t *testing.T, target string) *relay {
	t.Helper()
	r := startLine(t, target)
	t.Cleanup(r.end)
	return r
}

// startLine is startRelay for a relay that the caller ends.
func startLine(t *testing.T, target string) *relay {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &relay{ln: ln, target: target}
	r.wg.Go(func() {
		for {
			in, err := r.ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", r.target)
			if err != nil {
				_ = in.Close()
				continue
			}
			r.mu.Lock()
			r.conns = append(r.conns, in.(*net.TCPConn), out.(*net.TCPConn))
			over := r.over
			r.mu.Unlock()
			if over { // end did not see these
				r.reset()
			}
			r.wg.Go(func() { _, _ = io.Copy(out, in); _ = out.Close() })
			r.wg.Go(func() { _, _ = io.Copy(in, out); _ = in.Close() })
		}
	})
	return r
}

func (r *relay) end() {
	_ = r.ln.Close()
	r.mu.Lock()
	r.over = true
	r.mu.Unlock()
	r.reset()
	r.wg.Wait()
}

// reset ends every connection with a TCP reset, as a network that fails does: neither end
// gets an orderly end.
func (r *relay) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.conns {
		_ = c.SetLinger(0)
		_ = c.Close()
	}
	r.conns = nil
}

// A session whose TCP connection is reset connects again. Its subscription has one gap,
// and the device has it once, on the second connection.
func TestSessionAfterReset(t *testing.T) {
	leakcheck.Check(t)
	me := local(0)
	s, address := served(t, plc, server.WithRoute(me.NetID, loopback))
	r := startRelay(t, address)
	ctx := t.Context()
	k, err := client.DialSession(ctx, r.ln.Addr().String(), client.Reconnect{MinWait: 10 * time.Millisecond, MaxWait: 50 * time.Millisecond}, client.WithLocalAddr(me))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k.Close(); <-k.Done() })
	var mu sync.Mutex
	var got []int // the values, and -1 for a gap
	if _, err := k.Subscribe(ctx, plc, "Main.x", client.SubscribeRequest{Cycle: time.Millisecond}, func(u client.Update) {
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
	}); err != nil {
		t.Fatal(err)
	}
	heard := func(want ...int) func() bool {
		return func() bool {
			mu.Lock()
			defer mu.Unlock()
			if len(got) > len(want) {
				t.Fatalf("the handler got %v, want %v", got, want)
			}
			return len(got) == len(want)
		}
	}
	check := func(want ...int) {
		t.Helper()
		eventually(t, "the next update", heard(want...))
		mu.Lock()
		defer mu.Unlock()
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("the handler got %v, want %v", got, want)
			}
		}
	}
	set := func(v byte) {
		t.Helper()
		if err := s.SetValue("Main.x", []byte{v, 0}); err != nil {
			t.Fatal(err)
		}
	}
	check(7)
	set(8)
	check(7, 8)
	first, err := k.Client()
	if err != nil {
		t.Fatal(err)
	}
	r.reset()
	check(7, 8, -1)
	<-first.Done()
	if err := first.Err(); !errors.Is(err, client.ErrConnectionLost) {
		t.Error(err)
	}
	eventually(t, "the end of the first connection at the device, and the second one", func() bool {
		list := s.Clients()
		return s.Stats().Accepted == 2 && len(list) == 1 && list[0].Subscriptions == 1
	})
	check(7, 8, -1, 8) // the value of now
	set(9)
	check(7, 8, -1, 8, 9)
	again, err := k.WaitClient(ctx)
	if err != nil || again == first {
		t.Fatal(err)
	}
	if v, err := client.Read[int16](ctx, again.Device(plc), "Main.x"); err != nil || v != 9 {
		t.Error(v, err)
	}
	if st, at := k.Stats(), s.Stats(); st.Connections != 2 || st.Subscriptions != 1 || at.Connections != 1 || at.Malformed != 0 {
		t.Errorf("%+v, %+v", st, at)
	}
}

// A program with a session at the router of its machine, over a Unix socket. The router
// stops and another one starts in its place, with the device as it is after a restart:
// the session registers again, and its subscription has one gap and then the values of the
// new device. The first router has nothing left, the second one the subscription once.
func TestProgramSessionWhenTheRouterStartsAgain(t *testing.T) {
	leakcheck.Check(t)
	dir, err := os.MkdirTemp("", "ads") // that of the test is too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	start := func(value byte) (*server.Router, *server.Server) {
		t.Helper()
		r, err := server.NewRouter()
		if err != nil {
			t.Fatal(err)
		}
		d, err := server.New(plc)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(d.AddSymbol(server.Symbol{Name: "Main.x", Type: "INT", Writable: true, Data: []byte{value, 0}}), r.Add(d)); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- r.ServeLocal(ln, plc.NetID) }()
		t.Cleanup(func() {
			_ = r.Close()
			if err := <-done; !errors.Is(err, server.ErrClosed) {
				t.Error(err)
			}
			<-r.Done()
			if st := r.Stats(); st.Connections != 0 || st.Memory != 0 || len(r.Clients()) != 0 {
				t.Errorf("a router did not release: %+v, %+v", st, r.Clients())
			}
		})
		return r, d
	}
	first, _ := start(7)
	ctx := t.Context()
	k, err := client.DialSession(ctx, "unix:"+path, client.Reconnect{MinWait: 10 * time.Millisecond, MaxWait: 50 * time.Millisecond}, client.WithRegistration(0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k.Close(); <-k.Done() })
	var mu sync.Mutex
	var got []int // the values, and -1 for a gap
	if _, err := k.Subscribe(ctx, plc, "Main.x", client.SubscribeRequest{Cycle: time.Millisecond}, func(u client.Update) {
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
	}); err != nil {
		t.Fatal(err)
	}
	check := func(want ...int) {
		t.Helper()
		eventually(t, "the next update", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(got) >= len(want)
		})
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(got, want) {
			t.Fatalf("the handler got %v, want %v", got, want)
		}
	}
	check(7)
	before, err := k.Client()
	if err != nil {
		t.Fatal(err)
	}
	if list := first.Clients(); len(list) != 1 || list[0].Client != before.LocalAddr() || list[0].Subscriptions != 1 || list[0].Remote.IsValid() {
		t.Errorf("%+v", list)
	}
	_ = first.Close()
	<-first.Done()
	<-before.Done()
	if err := before.Err(); !errors.Is(err, client.ErrRouterStopped) || !errors.Is(err, client.ErrConnectionLost) {
		t.Error(err)
	}
	check(7, -1)
	if st := first.Stats(); st.Connections != 0 || st.Memory != 0 || len(first.Clients()) != 0 {
		t.Errorf("the router that stopped keeps %+v, %+v", st, first.Clients())
	}
	second, device := start(42)
	check(7, -1, 42)
	if err := device.SetValue("Main.x", []byte{43, 0}); err != nil {
		t.Fatal(err)
	}
	check(7, -1, 42, 43)
	again, err := k.WaitClient(ctx)
	if err != nil || again == before {
		t.Fatal(err)
	}
	list := second.Clients()
	if len(list) != 1 || list[0].Client != again.LocalAddr() || list[0].Subscriptions != 1 || again.LocalAddr().NetID != plc.NetID {
		t.Errorf("%s at the second router: %+v", again.LocalAddr(), list)
	}
	if st := k.Stats(); st.Connections != 2 || st.Subscriptions != 1 || st.Total.SamplesLost != 0 || st.Total.Unmatched != 0 {
		t.Errorf("%+v", st)
	}
}
