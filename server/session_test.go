// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/secure"
	"github.com/otfabric/go-ads/server"
)

// heard writes down what the handler of a subscription of a session gets: the first byte
// of each sample, and "gap".
type heard struct {
	mu   sync.Mutex
	list []string
	gaps []client.Gap
}

func (h *heard) add(u client.Update) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if u.Gap != nil {
		h.gaps, h.list = append(h.gaps, *u.Gap), append(h.list, "gap")
		return
	}
	h.list = append(h.list, fmt.Sprint(u.Sample.Data[0]))
}

func (h *heard) want(t *testing.T, want string, reason error) {
	t.Helper()
	synctest.Wait()
	h.mu.Lock()
	defer h.mu.Unlock()
	if got := strings.Join(h.list, " "); got != want {
		t.Errorf("the handler got %q, want %q", got, want)
	}
	for _, g := range h.gaps {
		if !errors.Is(g.Reason, reason) {
			t.Errorf("a gap because of %v, want %v", g.Reason, reason)
		}
	}
}

func setX(t *testing.T, d *server.Server, v byte) {
	t.Helper()
	if err := d.SetValue("Main.x", []byte{v, 0}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
}

var errUnreachable = errors.New("no way to the device")

// A session uses a device behind a forwarding router, and the router loses the device in
// the middle of a write. The write has an unknown outcome and ran once; while the device
// is away, a write is refused and does not reach it later; when it is back, the
// subscription has had one gap, and the device has it once. The session keeps its
// connection to the router all the time.
func TestSessionWhileTheRouterLosesTheDevice(t *testing.T) {
	cert, ca := testcert.New(t, nil, bubble), testcert.New(t, nil, bubble)
	for name, c := range map[string]struct {
		toDevice *secure.Client
		device   []server.Option
	}{
		"TCP to the device": {},
		"TLS to the device": {
			&secure.Client{Certificate: cert.Certificate, Fingerprints: []secure.Fingerprint{ca.Fingerprint()}},
			[]server.Option{server.WithTLS(secure.Server{Certificate: ca.Certificate, NetID: routerID, Peers: []secure.Peer{{NetID: gatewayID, Fingerprints: []secure.Fingerprint{cert.Fingerprint()}}}})},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}, TLS: c.toDevice}
			behindLink(t, f, c.device, func(t *testing.T, g gateway, d *server.Server, l *link) {
				const group = 0x9100
				var runs atomic.Int32
				entered, gate := make(chan struct{}, 1), make(chan struct{})
				if err := d.HandleChange(group, func(_ context.Context, r server.Request) ([]byte, error) {
					runs.Add(1)
					if r.Offset == 1 {
						entered <- struct{}{}
						<-gate
					}
					return nil, nil
				}); err != nil {
					t.Fatal(err)
				}
				ctx := t.Context()
				s, err := client.DialSession(ctx, "192.0.2.10", client.Reconnect{}, client.WithLocalAddr(source), client.WithDialer(g.ln.Dialer("192.0.2.20:50000")), client.WithRequestTimeout(5*time.Second))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = s.Close(); <-s.Done() }()
				var got heard
				if _, err := s.Subscribe(ctx, far, "Main.x", client.SubscribeRequest{}, got.add); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Second)
				setX(t, d, 8)
				got.want(t, "7 8", nil)
				k, err := s.Client()
				if err != nil {
					t.Fatal(err)
				}
				dev := k.Device(far)

				// The device has the write, and the way to it ends before the answer.
				result := make(chan error, 1)
				go func() { result <- dev.Write(ctx, group, 1, []byte{1}) }()
				<-entered
				synctest.Wait()
				l.set(nil, errUnreachable)
				l.cut()
				err = <-result
				if !errors.Is(err, client.ErrOutcomeUnknown) || !errors.Is(err, client.ErrTimeout) || errors.Is(err, client.ErrNotSent) || runs.Load() != 1 {
					t.Errorf("%v, and the device ran it %d times", err, runs.Load())
				}
				close(gate)
				got.want(t, "7 8 gap", client.ErrInvalidated)

				// Nothing reaches the device, and nothing waits for it.
				err = dev.Write(ctx, group, 0, []byte{2})
				if !errors.Is(err, adscodec.CodeHostUnreachable) || errors.Is(err, client.ErrOutcomeUnknown) {
					t.Error("a write without a way to the device:", err)
				}
				setX(t, d, 9)
				time.Sleep(10 * time.Second)
				got.want(t, "7 8 gap", client.ErrInvalidated)
				if n, held := runs.Load(), len(d.Clients()); n != 1 || held != 0 || d.Stats().Connections != 0 {
					t.Errorf("the device ran %d writes, and keeps %d clients on %d connections", n, held, d.Stats().Connections)
				}

				// The way is there again: the subscription comes back by itself.
				l.set(nil, nil)
				time.Sleep(time.Minute)
				setX(t, d, 10)
				got.want(t, "7 8 gap 9 10", client.ErrInvalidated)
				subscriptions := 0
				for _, info := range d.Clients() {
					subscriptions += info.Subscriptions
					if info.Client.NetID != gatewayID {
						t.Errorf("the device sees %s", info.Client)
					}
				}
				_, atRouter := heldAt(g.Clients(), ams.Addr{NetID: far.NetID}, source)
				if subscriptions != 1 || atRouter != 1 || runs.Load() != 1 {
					t.Errorf("%d subscriptions at the device, %d at the router, %d writes", subscriptions, atRouter, runs.Load())
				}
				if err := dev.Write(ctx, group, 0, []byte{3}); err != nil || runs.Load() != 2 {
					t.Error("a write after it:", err, runs.Load())
				}
				again, err := s.Client()
				if st := s.Stats(); err != nil || again != k || st.Connections != 1 || st.Subscriptions != 1 || st.Total.SamplesLost != 0 {
					t.Errorf("the session did not keep its connection to the router: %+v, %v", st, err)
				}
				lost := 0 // connections, not attempts to connect
				for _, e := range g.all() {
					if e.Kind == server.DeviceLost && !strings.Contains(e.Reason, errUnreachable.Error()) {
						lost++
					}
				}
				if st := d.Stats(); st.Accepted != 2 || st.Connections != 1 || lost != 1 || g.count(server.ChangeUnknown) != 1 || g.count(server.DeviceConnected) != 2 {
					t.Errorf("%+v, %v", st, g.all())
				}
			})
		})
	}
}

// A program of the machine with a session loses its connection to the router. It registers
// again and has another port; its subscription comes back after one gap. The router has
// nothing for the port of before, and the subscription once for the new one.
func TestSessionOfAProgram(t *testing.T) {
	withSite(t, nil, func(t *testing.T, s site) {
		var mu sync.Mutex
		var conns []net.Conn
		ctx := t.Context()
		k, err := client.DialSession(ctx, "127.0.0.1", client.Reconnect{}, client.WithRegistration(0), client.WithDialer(func(ctx context.Context, network, address string) (net.Conn, error) {
			c, err := s.local.Dialer("127.0.0.1:50000")(ctx, network, address)
			mu.Lock()
			defer mu.Unlock()
			conns = append(conns, c)
			return c, err
		}))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = k.Close(); <-k.Done() }()
		var got heard
		if _, err := k.Subscribe(ctx, plc, "Main.x", client.SubscribeRequest{}, got.add); err != nil {
			t.Fatal(err)
		}
		var elsewhere heard // a second device of the router
		if _, err := k.Subscribe(ctx, another, "Main.x", client.SubscribeRequest{}, elsewhere.add); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		setX(t, s.devices[0], 2)
		first, err := k.Client()
		if err != nil {
			t.Fatal(err)
		}
		before := first.LocalAddr()
		if _, n := heldAt(s.Clients(), plc, before); n != 1 || before != (ams.Addr{NetID: plc.NetID, Port: 32768}) {
			t.Fatalf("%s has %d subscriptions", before, n)
		}
		mu.Lock()
		_ = conns[0].Close()
		mu.Unlock()
		synctest.Wait()
		got.want(t, "1 2 gap", client.ErrConnectionLost)
		if list := s.Clients(); len(list) != 0 {
			t.Errorf("the router keeps something of a program that is gone: %+v", list)
		}
		again, err := k.WaitClient(ctx)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		setX(t, s.devices[0], 5)
		got.want(t, "1 2 gap 2 5", client.ErrConnectionLost) // the value of now, and the change
		setX(t, s.devices[2], 9)
		elsewhere.want(t, "3 gap 3 9", client.ErrConnectionLost)
		if _, n := heldAt(s.Clients(), another, again.LocalAddr()); n != 1 {
			t.Errorf("%d subscriptions at the second device", n)
		}
		now := again.LocalAddr()
		_, old := heldAt(s.Clients(), plc, before)
		_, held := heldAt(s.Clients(), plc, now)
		if now == before || now.NetID != plc.NetID || old != 0 || held != 1 || len(s.Clients()) != 2 {
			t.Errorf("the program is %s after %s, and the router has %+v", now, before, s.Clients())
		}
		if st := k.Stats(); st.Connections != 2 || st.Subscriptions != 2 || st.Total.SamplesLost != 0 || st.Total.Unmatched != 0 {
			t.Errorf("%+v", st)
		}
		// Another program can have the port of before, and gets nothing that was meant for it.
		other := s.register(t, before.Port)
		defer shut(t, other)
		if other.LocalAddr() != before {
			t.Fatal(other.LocalAddr())
		}
		setX(t, s.devices[0], 6)
		got.want(t, "1 2 gap 2 5 6", client.ErrConnectionLost)
		if st := other.Stats(); st.Notifications != 0 || st.Unmatched != 0 {
			t.Errorf("the next owner of the port got frames: %+v", st)
		}
		if st := s.Stats(); st.Unrouted != 0 || st.Malformed != 0 {
			t.Errorf("%+v", st)
		}
	})
}

// A session with Secure ADS loses its connection: the subscription comes back over TLS
// after one gap, and the device has it once, for the new connection.
func TestSecureSessionSubscription(t *testing.T) {
	for name, shared := range map[string]bool{"fingerprints": false, "shared CA": true} {
		t.Run(name, func(t *testing.T) {
			withTLS(t, shared, nil, func(t *testing.T, b *bench, s secure.Client) {
				var mu sync.Mutex
				var conns []net.Conn
				ctx := t.Context()
				k, err := client.DialSession(ctx, "plc", client.Reconnect{}, client.WithTLS(s), client.WithDialer(func(ctx context.Context, network, address string) (net.Conn, error) {
					c, err := b.ln.Dialer("192.0.2.20:5001")(ctx, network, address)
					mu.Lock()
					defer mu.Unlock()
					conns = append(conns, c)
					return c, err
				}))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = k.Close(); <-k.Done() }()
				var got heard
				if _, err := k.Subscribe(ctx, plc, "Main.rw", client.SubscribeRequest{}, got.add); err != nil {
					t.Fatal(err)
				}
				set := func(v byte) {
					t.Helper()
					if err := b.SetValue("Main.rw", []byte{v, 0}); err != nil {
						t.Fatal(err)
					}
					time.Sleep(time.Second)
				}
				time.Sleep(time.Second)
				set(2)
				first, err := k.Client()
				if err != nil {
					t.Fatal(err)
				}
				mu.Lock()
				_ = conns[0].Close()
				mu.Unlock()
				synctest.Wait()
				got.want(t, "0 2 gap", client.ErrConnectionLost)
				if list := b.Clients(); len(list) != 0 || b.Stats().Connections != 0 {
					t.Errorf("the device keeps something of the connection that ended: %+v", list)
				}
				again, err := k.WaitClient(ctx)
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Second)
				set(5)
				got.want(t, "0 2 gap 2 5", client.ErrConnectionLost)
				about, ok := again.Secure()
				list := b.Clients()
				if again == first || !ok || about.Router != routerID || about.Version != tls.VersionTLS13 || len(list) != 1 || list[0].Subscriptions != 1 || list[0].ConnID != 2 {
					t.Errorf("%+v, %t, %+v", about, ok, list)
				}
				mu.Lock()
				dials := len(conns)
				mu.Unlock()
				if st, at := k.Stats(), b.Stats(); st.Connections != 2 || st.Subscriptions != 1 || st.Total.Unmatched != 0 || at.Accepted != 2 || at.Connections != 1 || at.Malformed != 0 || dials != 2 {
					t.Errorf("%+v, %+v, %d connections made", st, at, dials)
				}
			})
		})
	}
}
