// SPDX-License-Identifier: MIT

package adsmqtt_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/adsmqtt"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/testcert"
	"github.com/otfabric/go-ads/server"
)

// leaks fails t when goroutines of this module, of go-ads or of the MQTT library still run
// at its end. Call it first, so that it runs after every other cleanup. It is the check of
// internal/leakcheck of go-ads, which does not know these packages in the version that this
// module needs.
func leaks(t *testing.T) {
	t.Helper()
	if _, again := checked.LoadOrStore(t, true); again {
		return // a second broker of the test: the check has to stay the last cleanup
	}
	t.Cleanup(func() {
		checked.Delete(t)
		var left []string
		for range 250 {
			if left = running(); len(left) == 0 {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Errorf("%d goroutines left:\n%s", len(left), strings.Join(left, "\n\n"))
	})
}

var checked sync.Map // the tests that leaks was called for

func running() (left []string) {
	b := make([]byte, 1<<20)
	b = b[:runtime.Stack(b, true)]
	for g := range strings.SplitSeq(string(b), "\n\n") {
		_, by, _ := strings.Cut(g, "created by ")
		for _, p := range []string{"github.com/otfabric/go-ads/adsmqtt.", "github.com/otfabric/go-ads/client.", "github.com/otfabric/go-ads/server.",
			"github.com/otfabric/go-ads/internal/", "github.com/eclipse/paho.mqtt.golang"} {
			if strings.HasPrefix(by, p) {
				left = append(left, g)
			}
		}
	}
	return left
}

// A client and a device do over a broker what they do over TCP: the table is that of
// package server.
func TestBehaviour(t *testing.T) {
	const frame = 8192 // a client of the version that this module needs reads a symbol with room for 4100 bytes
	b := startBroker(t)
	device, mine := b.config(plcID), b.config(clientID)
	device.Limits.FrameData, mine.Limits.FrameData = frame, frame
	s, _ := serve(t, device)
	b.online(t)
	c := dial(t, mine, client.WithLimits(client.Limits{FrameData: frame}))
	behaviour(t, carried{client: c, device: s, longest: frame - 12, wait: func(what string, ok func() bool) { t.Helper(); eventually(t, what, ok) }})
	if st := s.Stats(); st.Accepted != 1 || st.Connections != 1 {
		t.Errorf("%+v", st)
	}
	for _, p := range b.All("") {
		if p.Qos != 0 {
			t.Errorf("%s with QoS %d", p.TopicName, p.Qos)
		}
	}
}

func TestBehaviourIsACopy(t *testing.T) {
	body := func(name string) []byte {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		_, after, ok := bytes.Cut(b, []byte("\nimport ("))
		if !ok {
			t.Fatal(name, "has no imports")
		}
		return after
	}
	if !bytes.Equal(body("behaviour_test.go"), body("../server/behaviour_test.go")) {
		t.Error("behaviour_test.go differs from that of package server")
	}
}

// The limit of the transport alone: a frame that does not fit a message is not published,
// and the client says that nothing was sent.
func TestFrameThatDoesNotFit(t *testing.T) {
	const frame = 4000
	b := startBroker(t)
	device, mine := b.config(plcID), b.config(clientID)
	device.Limits.FrameData, mine.Limits.FrameData = 2*frame, frame
	var writes atomic.Int32
	s, _ := serve(t, device)
	if err := s.HandleChange(0x9200, func(context.Context, server.Request) ([]byte, error) { writes.Add(1); return nil, nil }); err != nil {
		t.Fatal(err)
	}
	b.online(t)
	c := dial(t, mine)
	d := c.Device(plc)
	if err := d.Write(t.Context(), 0x9200, 0, make([]byte, frame-12)); err != nil || writes.Load() != 1 {
		t.Fatal(err, writes.Load())
	}
	requests := len(b.All(plcID.String() + "/ams"))
	err := d.Write(t.Context(), 0x9200, 0, make([]byte, frame-11))
	if !errors.Is(err, client.ErrNotSent) || errors.Is(err, client.ErrOutcomeUnknown) {
		t.Error(err)
	}
	// The connection has ended with it. What a new one sends arrives behind anything of before.
	<-c.Done()
	again := dial(t, mine)
	if st, err := again.Device(plc).State(t.Context()); err != nil || st.ADS != adscodec.StateRun {
		t.Fatal(st, err)
	}
	if n, published := writes.Load(), len(b.All(plcID.String()+"/ams"))-requests; n != 1 || published != 1 {
		t.Errorf("the device got %d writes, and %d messages were published after the one that fits, want only the state", n, published)
	}
}

// Sixteen goroutines of two clients write to places of their own on one device, read them
// back, and each holds a subscription. The device has the last value of each, every client
// what it opened, and after their end nothing.
func TestConcurrent(t *testing.T) {
	const workers, rounds = 16, 20
	b := startBroker(t)
	s, _ := serve(t, b.config(plcID), server.WithPeer(otherID))
	if err := s.AddSymbol(server.Symbol{Name: "slots", Type: "ARRAY [0..15] OF UDINT", Size: 4 * workers, Writable: true}); err != nil {
		t.Fatal(err)
	}
	b.online(t)
	clients := []*client.Client{dial(t, b.config(clientID)), dial(t, b.config(otherID))}
	ctx := t.Context()
	var last [workers]atomic.Uint32
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			d, offset := clients[w%2].Device(plc), 2+4*uint32(w)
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
	all, err := s.Value("slots")
	if err != nil {
		t.Fatal(err)
	}
	for w := range workers {
		want := uint32(w+1)<<16 | rounds
		if got := binary.LittleEndian.Uint32(all[4*w:]); got != want {
			t.Errorf("place %d has %#x, want %#x", w, got, want)
		}
		eventually(t, "the last sample", func() bool { return last[w].Load() == want })
	}
	if v, _ := s.Value("Main.x"); !bytes.Equal(v, []byte{7, 0}) {
		t.Errorf("Main.x changed to %x", v)
	}
	list := s.Clients()
	if len(list) != 2 || list[0].Subscriptions != workers/2 || list[1].Subscriptions != workers/2 || list[0].Client.NetID == list[1].Client.NetID {
		t.Errorf("%+v", list)
	}
	for _, c := range clients {
		if st := c.Stats(); st.Subscriptions != workers/2 || st.SamplesLost != 0 || st.Unmatched != 0 || st.Malformed != 0 || st.Pending != 0 {
			t.Errorf("%s: %+v", c.LocalAddr(), st)
		}
	}
	// One client says that it goes, the other one just goes: the device keeps nothing.
	if err := clients[0].Shutdown(ctx); err != nil {
		t.Error(err)
	}
	_ = clients[1].Close()
	eventually(t, "the end of both clients at the device", func() bool { return len(s.Clients()) == 0 && s.Stats().Connections == 0 })
	if st := s.Stats(); st.Memory != 0 || st.Handlers != 0 || st.Malformed != 0 {
		t.Errorf("%+v", st)
	}
}

// A router with two devices behind one NetID is served on the network as a device is.
func TestRouter(t *testing.T) {
	b := startBroker(t)
	r, err := server.NewRouter(server.WithPeer(clientID))
	if err != nil {
		t.Fatal(err)
	}
	second := ams.Addr{NetID: plcID, Port: 852}
	var devices []*server.Server
	for i, addr := range []ams.Addr{plc, second} {
		s, err := server.New(addr)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(s.AddSymbol(server.Symbol{Name: "Main.x", Type: "INT", Writable: true, Data: []byte{byte(i + 1), 0}}), r.Add(s)); err != nil {
			t.Fatal(err)
		}
		devices = append(devices, s)
	}
	served := make(chan error, 1)
	ready := make(chan struct{})
	cfg := b.config(plcID)
	cfg.Events = func(e adsmqtt.Event) {
		if e.Kind == adsmqtt.Connected {
			close(ready)
		}
	}
	go func() { served <- adsmqtt.Serve(context.Background(), cfg, r) }()
	<-ready
	c, ctx := dial(t, b.config(clientID)), t.Context()
	for i, addr := range []ams.Addr{plc, second} {
		if v, err := client.Read[int16](ctx, c.Device(addr), "Main.x"); err != nil || v != int16(i+1) {
			t.Errorf("%s: %d, %v", addr, v, err)
		}
	}
	if err := client.Write(ctx, c.Device(second), "Main.x", int16(77)); err != nil {
		t.Fatal(err)
	}
	for i, want := range [][]byte{{1, 0}, {77, 0}} {
		if got, err := devices[i].Value("Main.x"); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s has %x, want %x", devices[i].Addr(), got, want)
		}
	}
	h, err := c.Device(second).Open(ctx, "Main.x")
	if err != nil {
		t.Fatal(err)
	}
	list := r.Clients()
	if len(list) != 2 || list[0].Device != plc || list[0].Handles != 0 || list[1].Device != second || list[1].Handles != 1 || list[1].Client != c.LocalAddr() {
		t.Errorf("%+v", list)
	}
	if _, err := c.Device(ams.Addr{NetID: plcID, Port: 853}).State(ctx); !errors.Is(err, adscodec.CodeTargetPortNotFound) {
		t.Error("a port that is not there:", err)
	}
	if err := h.Close(ctx); err != nil {
		t.Error(err)
	}
	// A client that the router does not let in gets no answer, and changes nothing.
	stranger := dial(t, b.config(otherID), client.WithRequestTimeout(200*time.Millisecond))
	err = client.Write(ctx, stranger.Device(plc), "Main.x", int16(5))
	if !errors.Is(err, client.ErrTimeout) || !errors.Is(err, client.ErrNotSent) {
		t.Error("a client without a route:", err)
	}
	if got, _ := devices[0].Value("Main.x"); !bytes.Equal(got, []byte{1, 0}) {
		t.Errorf("it changed the value to %x", got)
	}
	_ = r.Close()
	if err := <-served; !errors.Is(err, server.ErrClosed) {
		t.Error(err)
	}
	<-r.Done()
	if st := r.Stats(); st.Connections != 0 || st.Memory != 0 || st.Handlers != 0 {
		t.Errorf("%+v", st)
	}
	select {
	case <-c.Done(): // the router said that it is gone
	case <-time.After(30 * time.Second):
		t.Error("the client does not know that the router has gone")
	}
}

// A device and a client with certificates at a broker that wants them. A client that
// trusts another authority reaches nothing and publishes nothing.
func TestTLSWithDevice(t *testing.T) {
	ca := testcert.New(t, nil, testcert.Authority())
	broker, mine, its := testcert.New(t, ca, testcert.IP("127.0.0.1")), testcert.New(t, ca), testcert.New(t, ca)
	b := startBrokerTLS(t, &tls.Config{Certificates: []tls.Certificate{broker.Certificate}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.Pool(), MinVersion: tls.VersionTLS12})
	secured := func(id ams.NetID, cert *tls.Certificate) adsmqtt.Config {
		cfg := b.config(id)
		cfg.InsecurePlain, cfg.TLS = false, &adsmqtt.TLS{Roots: ca.Pool(), Certificate: cert}
		return cfg
	}
	s, _ := serve(t, secured(plcID, &its.Certificate))
	b.online(t)
	c, ctx := dial(t, secured(clientID, &mine.Certificate)), t.Context()
	d := c.Device(plc)
	if err := client.Write(ctx, d, "Main.x", int16(1234)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Value("Main.x"); err != nil || !bytes.Equal(got, []byte{0xD2, 0x04}) {
		t.Errorf("the device has %x, %v", got, err)
	}
	if v, err := client.Read[int16](ctx, d, "Main.x"); err != nil || v != 1234 {
		t.Error(v, err)
	}
	var value atomic.Int32
	if _, err := d.Subscribe(ctx, client.SubscribeRequest{Group: server.SymbolGroup, Length: 2, Cycle: time.Millisecond}, func(sm client.Sample) {
		value.Store(int32(binary.LittleEndian.Uint16(sm.Data)))
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetValue("Main.x", []byte{5, 0}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the sample of the change", func() bool { return value.Load() == 5 })
	if list := s.Clients(); len(list) != 1 || list[0].Subscriptions != 1 || list[0].Client != c.LocalAddr() {
		t.Errorf("%+v", list)
	}

	published := len(b.All(""))
	for name, change := range map[string]func(*adsmqtt.Config){
		"another authority": func(cfg *adsmqtt.Config) {
			cfg.TLS = &adsmqtt.TLS{Roots: testcert.New(t, nil).Pool(), Certificate: &mine.Certificate}
		},
		"no certificate": func(cfg *adsmqtt.Config) { cfg.TLS = &adsmqtt.TLS{Roots: ca.Pool()} },
		"a certificate of another authority": func(cfg *adsmqtt.Config) {
			cfg.TLS = &adsmqtt.TLS{Roots: ca.Pool(), Certificate: &testcert.New(t, nil).Certificate}
		},
	} {
		cfg := secured(otherID, &mine.Certificate)
		change(&cfg)
		if k, err := adsmqtt.Dial(ctx, cfg); err == nil {
			_ = k.Close()
			t.Errorf("%s: connected", name)
		}
	}
	if st := s.Stats(); st.Accepted != 1 || len(s.Clients()) != 1 {
		t.Errorf("the device heard of the refused clients: %+v", st)
	}
	for _, p := range b.All("")[published:] {
		if strings.Contains(p.TopicName, otherID.String()) || !strings.Contains(p.TopicName, clientID.String()+"/ams") {
			t.Errorf("a message on %s after the refused clients", p.TopicName)
		}
	}
	if v, _ := s.Value("Main.x"); !bytes.Equal(v, []byte{5, 0}) {
		t.Errorf("the value is %x", v)
	}
}

// A router at the broker forwards its NetID to a device on TCP: a gateway between the two
// transports. The device sees the router only, and what the client holds is at the router.
func TestForwardingRouter(t *testing.T) {
	b := startBroker(t)
	gateway := ams.NetID{192, 0, 2, 50, 1, 1}
	d, err := server.New(plc, server.WithRoute(gateway, netip.MustParseAddr("127.0.0.1")))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.AddSymbol(server.Symbol{Name: "Main.x", Type: "INT", Writable: true, Data: []byte{7, 0}}); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	atDevice := make(chan error, 1)
	go func() { atDevice <- d.Serve(ln) }()
	r, err := server.NewRouter(server.WithPeer(clientID))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Forward(server.Forwarding{Target: plcID, Address: ln.Addr().String(), Source: gateway,
		Rules: []server.ForwardRule{{Clients: []ams.NetID{clientID}, Ports: []uint16{plc.Port}, Access: server.Full}}}); err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	ready := make(chan struct{})
	cfg := b.config(plcID)
	cfg.Events = func(e adsmqtt.Event) {
		if e.Kind == adsmqtt.Connected {
			close(ready)
		}
	}
	go func() { served <- adsmqtt.Serve(context.Background(), cfg, r) }()
	<-ready
	c, ctx := dial(t, b.config(clientID)), t.Context()
	dev := c.Device(plc)
	if err := client.Write(ctx, dev, "Main.x", int16(77)); err != nil {
		t.Fatal(err)
	}
	if got, err := d.Value("Main.x"); err != nil || !bytes.Equal(got, []byte{77, 0}) {
		t.Errorf("the device has %x, %v", got, err)
	}
	samples := make(chan int16, 16)
	sub, err := dev.Subscribe(ctx, client.SubscribeRequest{Group: server.SymbolGroup, Length: 2, Mode: adscodec.TransOnChange, Cycle: time.Millisecond}, func(s client.Sample) {
		samples <- int16(binary.LittleEndian.Uint16(s.Data))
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
	if list := d.Clients(); len(list) != 1 || list[0].Client.NetID != gateway || list[0].Subscriptions != 1 {
		t.Errorf("the device sees %+v", list)
	}
	if list := r.Clients(); len(list) != 1 || list[0].Client != c.LocalAddr() || list[0].Subscriptions != 1 || list[0].Device.NetID != plcID {
		t.Errorf("the router has %+v", list)
	}
	if _, err := c.Device(ams.Addr{NetID: plcID, Port: 852}).State(ctx); !errors.Is(err, adscodec.CodeTargetPortNotFound) {
		t.Error("a port without a rule:", err)
	}
	if err := sub.Unsubscribe(ctx); err != nil {
		t.Error(err)
	}
	if list := d.Clients(); len(list) != 1 || list[0].Subscriptions != 0 {
		t.Errorf("after Unsubscribe the device has %+v", list)
	}
	_ = r.Close()
	if err := <-served; !errors.Is(err, server.ErrClosed) {
		t.Error(err)
	}
	<-r.Done()
	eventually(t, "the end of the connection of the router at the device", func() bool { return d.Stats().Connections == 0 })
	if st, at := r.Stats(), d.Stats(); st.Connections != 0 || st.Memory != 0 || at.Accepted != 1 || at.Malformed != 0 || len(d.Clients()) != 0 {
		t.Errorf("%+v, %+v", st, at)
	}
	_ = d.Close()
	if err := <-atDevice; !errors.Is(err, server.ErrClosed) {
		t.Error(err)
	}
}

// A request that is cancelled while the device works on it: the caller does not know the
// outcome, the handler runs once and to its end, its answer is counted as one that nobody
// waits for, and the next request has its own answer. One that is cancelled before it
// begins is not sent.
func TestCancelled(t *testing.T) {
	b := startBroker(t)
	s, _ := serve(t, b.config(plcID))
	entered, gate := make(chan struct{}, 1), make(chan struct{})
	var changes atomic.Int32
	if err := s.HandleChange(0x9100, func(_ context.Context, r server.Request) ([]byte, error) {
		entered <- struct{}{}
		<-gate
		changes.Add(1)
		return nil, s.SetValue("Main.x", r.Data)
	}); err != nil {
		t.Fatal(err)
	}
	c := dial(t, b.config(clientID))
	d := c.Device(plc)
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() { result <- d.Write(ctx, 0x9100, 0, []byte{0x51, 0}) }()
	<-entered
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) || !errors.Is(err, client.ErrOutcomeUnknown) || errors.Is(err, client.ErrNotSent) {
		t.Error(err)
	}
	if v, err := client.Read[int16](t.Context(), d, "Main.x"); err != nil || v != 7 || s.Stats().Handlers != 1 {
		t.Errorf("while the handler runs: %d, %v, %+v", v, err, s.Stats())
	}
	gate <- struct{}{}
	eventually(t, "the answer that nobody waits for", func() bool { return c.Stats().Unmatched == 1 })
	if st := c.Stats(); st.Pending != 0 || changes.Load() != 1 || s.Stats().Handlers != 0 {
		t.Errorf("%+v, %d changes, %+v", st, changes.Load(), s.Stats())
	}
	if v, err := client.Read[int16](t.Context(), d, "Main.x"); err != nil || v != 0x51 {
		t.Errorf("after the handler: %d, %v", v, err)
	}
	ended, stop := context.WithCancel(t.Context())
	stop()
	requests := s.Stats().Requests
	if err := d.Write(ended, 0x9100, 0, []byte{0x52, 0}); !errors.Is(err, client.ErrNotSent) {
		t.Error(err)
	}
	// A request behind it shows that the one before did not arrive.
	if _, err := d.State(t.Context()); err != nil || s.Stats().Requests != requests+1 || len(entered) != 0 || changes.Load() != 1 {
		t.Errorf("%v, %d requests more, %d changes", err, s.Stats().Requests-requests, changes.Load())
	}
}
