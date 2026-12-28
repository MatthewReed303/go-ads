// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"errors"
	"net"
	"slices"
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

// deaf is a connection of a client that stops reading when it is told to.
type deaf struct {
	net.Conn
	stop   atomic.Bool
	closed chan struct{}
	once   sync.Once
}

func (c *deaf) Read(b []byte) (int, error) {
	if c.stop.Load() {
		<-c.closed
		return 0, net.ErrClosed
	}
	return c.Conn.Read(b)
}

func (c *deaf) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// deafen returns an option for a client, and the connection that it will have.
func deafen(dial func(ctx context.Context, network, address string) (net.Conn, error)) (client.Option, *deaf) {
	d := &deaf{closed: make(chan struct{})}
	return client.WithDialer(func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := dial(ctx, network, address)
		d.Conn = c
		return d, err
	}), d
}

// arrivals notes when the samples of a subscription came.
type arrivals struct {
	mu   sync.Mutex
	at   []time.Time
	lost uint64
}

func (a *arrivals) add(s client.Sample) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.at, a.lost = append(a.at, time.Now()), a.lost+s.Lost
}

// regular reports whether a sample came in every cycle since the first one, and none was
// lost.
func (a *arrivals) regular(t *testing.T, who string, cycle, during time.Duration) {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if want := int(during / cycle); len(a.at) < want || a.lost != 0 {
		t.Errorf("%s: %d samples in %v, want %d; %d lost", who, len(a.at), during, want, a.lost)
	}
	for i := 1; i < len(a.at); i++ {
		if gap := a.at[i].Sub(a.at[i-1]); gap != cycle {
			t.Errorf("%s: sample %d came %v after the one before, with a cycle of %v", who, i, gap, cycle)
			return
		}
	}
}

const cycle = 100 * time.Millisecond

func cyclic(t *testing.T, d *client.Device, handler func(client.Sample)) *client.Subscription {
	t.Helper()
	s, err := d.Subscribe(t.Context(), client.SubscribeRequest{Group: server.SymbolGroup, Length: 2, Mode: adscodec.TransCyclic, Cycle: cycle}, handler)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A client behind a router that subscribes and does not read any more loses its
// connection after the frame timeout, and what it held. Until then the router keeps a
// bounded amount for it. A client of the same device and one of another device get every
// sample in its cycle and every answer at once, before and after.
func TestSlowSubscriberBehindRouter(t *testing.T) {
	limits := server.Limits{Memory: 1 << 20}
	withSite(t, []server.Option{server.WithLimits(limits)}, func(t *testing.T, s site) {
		option, conn := deafen(s.ln.Dialer("192.0.2.21:50000"))
		slow := s.remote(t, other, option)
		same, elsewhere := s.remote(t, source), s.register(t, 0)
		defer shut(t, same)
		defer shut(t, elsewhere)
		slowSubscriber(t, slowCase{
			client: slow, slow: slow.Device(plc), conn: conn, same: same.Device(plc), elsewhere: elsewhere.Device(another),
			stats: s.Stats, limits: limits, events: gateway{routed: s.routed}.all,
			heldBySlow: func() (int, int) { return heldAt(s.Clients(), plc, other) },
			heldBySame: func() (int, int) { return heldAt(s.Clients(), plc, source) },
		})
		if st := s.Stats(); st.Delayed == 0 {
			t.Errorf("nothing was put off for the slow client: %+v", st)
		}
		shut(t, slow)
	})
}

// The same through a router that forwards to a device on another machine: the device is
// not held up by the client, and has nothing of it afterwards.
func TestSlowSubscriberBehindForwardingRouter(t *testing.T) {
	limits := server.Limits{Memory: 1 << 20}
	f := server.Forwarding{Rules: []server.ForwardRule{rule(server.Full)}}
	opts := []server.Option{server.WithLimits(limits)}
	atDeviceWith(t, opts, f, nil, func(t *testing.T, g gateway, d *server.Server) {
		join(t, g.routed, device(t, plc, 1))
		option, conn := deafen(g.ln.Dialer("192.0.2.21:50000"))
		slow := g.dial(t, other, option)
		same, elsewhere := g.dial(t, source), g.dial(t, ams.Addr{NetID: clientID, Port: 33001})
		defer shut(t, same)
		defer shut(t, elsewhere)
		subscriptions := func() (n int) {
			for _, c := range d.Clients() {
				n += c.Subscriptions
			}
			return n
		}
		slowSubscriber(t, slowCase{
			client: slow, slow: slow.Device(far), conn: conn, same: same.Device(far), elsewhere: elsewhere.Device(plc),
			stats: g.Stats, limits: limits, events: g.all,
			heldBySlow: func() (int, int) { return heldAt(g.Clients(), ams.Addr{NetID: far.NetID}, other) },
			heldBySame: func() (int, int) { return heldAt(g.Clients(), ams.Addr{NetID: far.NetID}, source) },
			atDevice:   subscriptions,
		})
		if st := d.Stats(); st.Delayed != 0 || st.Connections != 1 || g.dials.Load() != 1 {
			t.Errorf("the device was held up, or lost its connection: %+v", st)
		}
		shut(t, slow)
	})
}

type slowCase struct {
	client                 *client.Client // the slow one
	slow, same, elsewhere  *client.Device
	conn                   *deaf
	stats                  func() server.Stats
	limits                 server.Limits
	events                 func() []server.Event
	heldBySlow, heldBySame func() (handles, subscriptions int)
	atDevice               func() int // subscriptions at the device on the other machine, if there is one
}

func slowSubscriber(t *testing.T, c slowCase) {
	t.Helper()
	ctx := t.Context()
	var ofSlow, ofSame, ofElsewhere arrivals
	held, err := c.same.Open(ctx, "Main.x")
	if err != nil {
		t.Fatal(err)
	}
	cyclic(t, c.same, ofSame.add)
	others := map[string]*client.Device{"the same device": c.same}
	if c.elsewhere != nil {
		cyclic(t, c.elsewhere, ofElsewhere.add)
		others["another device"] = c.elsewhere
	}
	time.Sleep(time.Second)
	synctest.Wait()
	without := c.stats().Memory // what the two others cost
	if _, err := c.slow.Open(ctx, "Main.x"); err != nil {
		t.Fatal(err)
	}
	cyclic(t, c.slow, ofSlow.add)
	time.Sleep(time.Second)
	synctest.Wait()
	if h, n := c.heldBySlow(); h != 1 || n != 1 {
		t.Fatalf("the slow client holds %d handles and %d subscriptions", h, n)
	}
	if c.atDevice != nil && c.atDevice() != 2 {
		t.Fatal(c.atDevice(), "subscriptions at the device")
	}
	before := c.stats()
	c.conn.stop.Store(true)
	start := time.Now()
	most := int64(0)
	for time.Since(start) < 15*time.Second { // longer than a frame may take to leave
		time.Sleep(time.Second / 2)
		for name, d := range others {
			asked := time.Now()
			if st, err := d.State(ctx); err != nil || st.ADS != adscodec.StateRun || time.Since(asked) != 0 {
				t.Errorf("a client of %s waited %v: %v, %v", name, time.Since(asked), st, err)
			}
		}
		most = max(most, c.stats().Memory)
	}
	synctest.Wait()
	if most <= before.Memory || most > int64(c.limits.Memory) {
		t.Errorf("%d bytes were kept at most, %d before the client stopped reading, with a limit of %d", most, before.Memory, c.limits.Memory)
	}
	after := c.stats()
	if after.Connections != before.Connections-1 || after.Memory != without {
		t.Errorf("the slow client is still connected, or something is kept for it: %+v", after)
	}
	ended := 0
	for _, e := range c.events() {
		if e.Kind == server.ConnectionClosed {
			ended++
			if at := e.Time.Sub(start); e.Remote.Addr() != otherIP || at < 10*time.Second || at > 11*time.Second {
				t.Errorf("the connection of %s ended after %v: %s", e.Remote, at, e.Reason)
			}
		}
	}
	if ended != 1 {
		t.Errorf("%d connections ended, want that of the slow client only", ended)
	}
	if h, n := c.heldBySlow(); h != 0 || n != 0 {
		t.Errorf("the slow client still holds %d handles and %d subscriptions", h, n)
	}
	if h, n := c.heldBySame(); h != 1 || n != 1 {
		t.Errorf("the other client of the device holds %d handles and %d subscriptions", h, n)
	}
	if c.atDevice != nil && c.atDevice() != 1 {
		t.Errorf("%d subscriptions at the device, want that of the other client only", c.atDevice())
	}
	ofSame.regular(t, "the same device", cycle, time.Since(start))
	if c.elsewhere != nil {
		ofElsewhere.regular(t, "another device", cycle, time.Since(start))
	}
	if n := len(ofSlow.at); n == 0 || n > 15 {
		t.Errorf("the slow client got %d samples, all from before it stopped reading", n)
	}
	if _, err := held.Read(ctx); err != nil {
		t.Error("the handle of the other client:", err)
	}
	// The slow client hears of it when it reads again.
	_ = c.conn.Close()
	<-c.client.Done()
	if err := c.client.Err(); !errors.Is(err, client.ErrConnectionLost) {
		t.Error("the slow client:", err)
	}
}

// The same without a router and with TLS: records that the client does not take stay with
// the device, which gives the connection up after the frame timeout.
func TestSlowSubscriberWithTLS(t *testing.T) {
	limits := server.Limits{Memory: 1 << 20}
	c1, c2, own := testcert.New(t, nil, bubble), testcert.New(t, nil, bubble), testcert.New(t, nil, bubble)
	trusted := secure.Server{Certificate: own.Certificate, NetID: routerID, Peers: []secure.Peer{
		{NetID: clientID, Fingerprints: []secure.Fingerprint{c1.Fingerprint()}}, {NetID: otherID, Fingerprints: []secure.Fingerprint{c2.Fingerprint()}}}}
	as := func(c *testcert.Cert) client.Option {
		return client.WithTLS(secure.Client{Certificate: c.Certificate, Fingerprints: []secure.Fingerprint{own.Fingerprint()}})
	}
	opts := []server.Option{server.WithLimits(limits), server.WithTLS(trusted), server.WithRoute(otherID, otherIP)}
	run(t, opts, func(t *testing.T, b *bench) {
		if err := b.AddSymbol(server.Symbol{Name: "Main.x", Type: "INT", Writable: true}); err != nil {
			t.Fatal(err)
		}
		option, conn := deafen(b.ln.Dialer("192.0.2.21:50000"))
		slow, err := client.Dial(t.Context(), "plc", client.WithLocalAddr(other), as(c2), option)
		if err != nil {
			t.Fatal(err)
		}
		same, err := secured(t, b, as(c1), client.WithRequestTimeout(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		slowSubscriber(t, slowCase{
			client: slow, slow: slow.Device(plc), conn: conn, same: same.Device(plc),
			stats: b.Stats, limits: limits,
			events: func() []server.Event {
				synctest.Wait()
				b.mu.Lock()
				defer b.mu.Unlock()
				return slices.Clone(b.events)
			},
			heldBySlow: func() (int, int) { return heldAt(b.Clients(), plc, other) },
			heldBySame: func() (int, int) { return heldAt(b.Clients(), plc, source) },
		})
		if st := b.Stats(); st.Delayed == 0 {
			t.Errorf("nothing was put off for the slow client: %+v", st)
		}
		shut(t, slow)
	})
}
