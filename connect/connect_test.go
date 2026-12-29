// SPDX-License-Identifier: MIT

package connect

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/discovery"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/server"
)

var (
	deviceID = ams.NetID{192, 0, 2, 10, 1, 1}
	otherID  = ams.NetID{192, 0, 2, 11, 1, 1}
	myID     = ams.NetID{127, 0, 0, 1, 1, 1}
)

// box is a device on this machine: UDP answers, and TCP that depends on the route.
type box struct {
	udp     string
	tcp     atomic.Value // the address that is dialed now
	routed  string       // that of a server with a route for us
	without string       // and one without
	mu      sync.Mutex
	added   []discovery.RouteRequest
	refuse  error
	keep    bool // it says that it added the route, and did not
}

func (b *box) requests() []discovery.RouteRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.added
}

func (b *box) set(refuse error, keep bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refuse, b.keep = refuse, keep
}

func serve(t *testing.T, id ams.NetID, opts ...server.Option) string {
	t.Helper()
	s, err := server.New(ams.Addr{NetID: id, Port: adscodec.PortSystemService}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Serve(ln) }()
	t.Cleanup(func() { _ = s.Close(); <-s.Done() })
	return ln.Addr().String()
}

func newBox(t *testing.T) *box {
	t.Helper()
	leakcheck.Check(t)
	b := &box{
		routed:  serve(t, deviceID, server.WithRoute(myID, netip.MustParseAddr("127.0.0.1"))),
		without: serve(t, deviceID, server.WithRoute(otherID, netip.MustParseAddr("192.0.2.11"))),
	}
	b.tcp.Store(b.without)
	r, err := discovery.NewResponder(discovery.Info{NetID: deviceID, Name: "BOX"}, func(_ context.Context, q discovery.RouteRequest) error {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.added = append(b.added, q)
		if b.refuse == nil && !b.keep {
			b.tcp.Store(b.routed)
		}
		return b.refuse
	})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Serve(conn) }()
	t.Cleanup(func() { _ = r.Close(); <-done })
	b.udp = conn.LocalAddr().String()
	return b
}

// options are those for the box. The route has nothing but the user.
func (b *box) options(route bool) Options {
	o := Options{
		DiscoveryAddress: b.udp,
		Discovery:        []discovery.Option{discovery.InsecureSendPasswordInClear(), discovery.WithTimeout(2 * time.Second)},
		Client: []client.Option{client.WithDialer(func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, b.tcp.Load().(string))
		}), client.WithRequestTimeout(2 * time.Second)},
	}
	if route {
		o.Route = &discovery.Route{UserName: "Administrator", Password: "s3cret"}
	}
	return o
}

// failed checks an error of Dial, which never shows the login.
func failed(t *testing.T, err error, stage Stage, route RouteState, wants ...error) {
	t.Helper()
	e, ok := errors.AsType[*Error](err)
	if !ok || e.Stage != stage || e.Route != route {
		t.Errorf("%v, want stage %q and route %s", err, stage, route)
		return
	}
	for _, want := range wants {
		if !errors.Is(err, want) {
			t.Errorf("%v does not match %v", err, want)
		}
	}
	if strings.Contains(err.Error(), "s3cret") || !strings.Contains(err.Error(), stage.String()) {
		t.Error(err)
	}
}

func TestDial(t *testing.T) {
	ctx := t.Context()
	b := newBox(t)
	_, err := Dial(ctx, "127.0.0.1", b.options(false))
	failed(t, err, StageConnect, RouteNotAdded, ErrRouteMissing, client.ErrConnectionLost)
	if len(b.requests()) != 0 {
		t.Error("a route without asking")
	}
	for range 2 { // the second one has the route
		had := b.tcp.Load() == b.routed
		c, err := Dial(ctx, "127.0.0.1:48898", b.options(true))
		if err != nil {
			t.Fatal(err)
		}
		if c.NetID != deviceID || c.State.ADS != adscodec.StateRun || c.RouteAdded == had || c.Client.LocalAddr().NetID != myID {
			t.Errorf("%+v", c)
		}
		_ = c.Client.Close()
		<-c.Client.Done()
	}
	if len(b.requests()) != 1 || b.requests()[0].NetID != myID || b.requests()[0].Address != "127.0.0.1" || b.requests()[0].Name != "127.0.0.1" {
		t.Errorf("%+v", b.requests())
	}
	// With the NetID, no datagram is needed.
	o := b.options(false)
	o.NetID, o.DiscoveryAddress = deviceID, "invalid address"
	c, err := Dial(ctx, "127.0.0.1", o)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Client.Close()
	<-c.Client.Done()
}

func TestDialAnotherDevice(t *testing.T) {
	b := newBox(t)
	o := b.options(true)
	o.NetID = otherID
	_, err := Dial(t.Context(), "127.0.0.1", o)
	failed(t, err, StageIdentify, RouteNotAdded, client.ErrOtherDevice)
	b.tcp.Store(b.routed) // the router is reached, and does not know that NetID
	_, err = Dial(t.Context(), "127.0.0.1", o)
	failed(t, err, StageConnect, RouteNotAdded, client.ErrOtherDevice, adscodec.CodeTargetMachineNotFound)
	if len(b.requests()) != 0 {
		t.Error("a route at another device")
	}
}

func TestDialRouteFails(t *testing.T) {
	ctx := t.Context()
	b := newBox(t)
	o := b.options(true)
	o.Discovery = nil
	_, err := Dial(ctx, "127.0.0.1", o)
	failed(t, err, StageRoute, RouteNotAdded, discovery.ErrPasswordInClear)
	o = b.options(true)
	o.Route.NetID = otherID
	_, err = Dial(ctx, "127.0.0.1", o)
	failed(t, err, StageRoute, RouteNotAdded, client.ErrNotSent)
	o = b.options(true)
	_, err = Dial(ctx, "a b", o) // the dialer of the test ignores the address
	failed(t, err, StageRoute, RouteNotAdded, client.ErrNotSent)
	if len(b.requests()) != 0 {
		t.Errorf("%+v", b.requests())
	}
	b.set(adscodec.CodeInvalidAccess, false)
	_, err = Dial(ctx, "127.0.0.1", o)
	failed(t, err, StageRoute, RouteNotAdded, adscodec.CodeInvalidAccess)
	b.set(nil, true)
	_, err = Dial(ctx, "127.0.0.1", o)
	failed(t, err, StageReconnect, RouteAdded, ErrRouteMissing)
	if len(b.requests()) != 2 {
		t.Errorf("%d requests", len(b.requests()))
	}
}

// answers is a UDP peer that identifies itself and then says nothing about a route.
func answers(t *testing.T, times int) string {
	t.Helper()
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { _ = conn.Close(); <-done })
	go func() {
		defer close(done)
		buf := make([]byte, 2048)
		for n := 0; ; {
			size, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			m, err := adscodec.ParseServiceMessage(buf[:size])
			if err != nil || m.Service != adscodec.ServiceIdentify || n >= times {
				continue
			}
			n++
			a := adscodec.ServiceMessage{Service: m.Service | adscodec.ServiceAnswer, InvokeID: m.InvokeID, Source: ams.Addr{NetID: deviceID, Port: adscodec.PortSystemService},
				Tags: []adscodec.ServiceTag{{ID: adscodec.TagVersion, Data: binary.LittleEndian.AppendUint16([]byte{3, 1}, 4026)}}}
			b, err := a.Append(nil)
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = conn.WriteTo(b, from)
		}
	}()
	return conn.LocalAddr().String()
}

func TestDialSilence(t *testing.T) {
	b := newBox(t)
	o := b.options(true)
	o.Discovery = append(o.Discovery, discovery.WithTimeout(200*time.Millisecond))
	o.DiscoveryAddress = answers(t, 0)
	_, err := Dial(t.Context(), "127.0.0.1", o)
	failed(t, err, StageIdentify, RouteNotAdded, discovery.ErrTimeout)
	o.DiscoveryAddress = answers(t, 1) // not when a route is to be added
	_, err = Dial(t.Context(), "127.0.0.1", o)
	failed(t, err, StageIdentify, RouteNotAdded, discovery.ErrTimeout)
	// The answers that do come have to come in time, and the one that does not takes all of it.
	for _, d := range []time.Duration{200 * time.Millisecond, 2 * time.Second, 20 * time.Second} {
		more := o
		more.Discovery = append(slices.Clone(o.Discovery), discovery.WithTimeout(d))
		more.DiscoveryAddress = answers(t, 2)
		var stage *Error
		if _, err = Dial(t.Context(), "127.0.0.1", more); errors.As(err, &stage) && stage.Stage == StageRoute {
			break
		}
	}
	failed(t, err, StageRoute, RouteUnknown, discovery.ErrOutcomeUnknown)
	// By default the datagrams go to the same host.
	for _, address := range []string{"127.0.0.1", "127.0.0.1:1"} {
		_, err = Dial(t.Context(), address, Options{Discovery: []discovery.Option{discovery.WithTimeout(100 * time.Millisecond)}})
		failed(t, err, StageIdentify, RouteNotAdded)
	}
	// Nobody listens: that is no missing route.
	b.tcp.Store("127.0.0.1:1")
	_, err = Dial(t.Context(), "127.0.0.1", b.options(true))
	failed(t, err, StageConnect, RouteNotAdded)
	if errors.Is(err, ErrRouteMissing) || len(b.requests()) != 0 {
		t.Error(err)
	}
}

// An answer that cannot be read does not lead to a route.
func TestDialUnreadable(t *testing.T) {
	b := newBox(t)
	for _, text := range []string{"HTTP/1.1 400 Bad Request\r\n\r\n", "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n"} {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			if c, err := ln.Accept(); err == nil {
				_, _ = c.Read(make([]byte, 100))
				_, _ = c.Write([]byte(text))
				_ = c.Close()
			}
		}()
		b.tcp.Store(ln.Addr().String())
		_, err = Dial(t.Context(), "127.0.0.1", b.options(true))
		failed(t, err, StageConnect, RouteNotAdded)
		if errors.Is(err, ErrRouteMissing) || len(b.requests()) != 0 {
			t.Error(err)
		}
		_ = ln.Close()
	}
}

func TestNames(t *testing.T) {
	if Stage(0).String() != "Stage(0)" || Stage(5).String() != "Stage(5)" || RouteUnknown.String() != "unknown" {
		t.Error(Stage(0), Stage(5), RouteUnknown)
	}
}
