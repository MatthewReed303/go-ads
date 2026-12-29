// SPDX-License-Identifier: MIT

package testbroker_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/eclipse/paho.mqtt.golang/packets"
	"github.com/otfabric/go-ads/adsmqtt"
	"github.com/otfabric/go-ads/adsmqtt/internal/testbroker"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/server"
)

var (
	device = ams.Addr{NetID: ams.NetID{192, 0, 2, 10, 1, 1}, Port: 851}
	local  = ams.NetID{192, 0, 2, 20, 1, 1}
)

// The broker carries what the tests and the example rely on: a device and a client
// talk through it, it keeps retained messages, sends a last will, and does what its
// switches say.
func TestBroker(t *testing.T) {
	leakcheck.Check(t)
	b, err := testbroker.Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	cfg := adsmqtt.Config{Address: b.Addr(), Network: "Line1", NetID: local, InsecurePlain: true}

	s, err := server.New(device, server.WithPeer(local))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSymbol(server.Symbol{Name: "Main.x", Type: "INT", Writable: true, Data: []byte{7, 0}}); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{}, 1)
	at := cfg
	at.NetID = device.NetID
	at.Events = func(e adsmqtt.Event) {
		if e.Kind == adsmqtt.Connected {
			select {
			case ready <- struct{}{}:
			default:
			}
		}
	}
	served := make(chan error, 1)
	go func() { served <- adsmqtt.Serve(context.Background(), at, s) }()
	<-ready

	c, err := adsmqtt.Dial(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := client.Read[int16](t.Context(), c.Device(device), "Main.x"); err != nil || v != 7 {
		t.Error(v, err)
	}
	if len(b.All("/ams")) == 0 || len(b.All("/ams/res")) == 0 {
		t.Error("no request or no answer went through the broker")
	}

	// The document of the device is retained: somebody who comes later gets it.
	var stations []adsmqtt.Station
	for _, d := range []time.Duration{100 * time.Millisecond, time.Second, 10 * time.Second} { // it takes all the time that it has
		if stations, err = adsmqtt.Discover(t.Context(), cfg, d); err != nil || len(stations) > 1 {
			break
		}
	}
	if err != nil || len(stations) != 2 || !stations[0].Online {
		t.Error(stations, err)
	}

	// A message is delivered as often as Change says.
	b.Mu.Lock()
	b.Change = func(*packets.PublishPacket) int { return 0 }
	b.Mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	_, err = c.Device(device).State(ctx)
	cancel()
	if !errors.Is(err, client.ErrOutcomeUnknown) {
		t.Error(err)
	}
	b.Mu.Lock()
	b.Change = nil
	b.Mu.Unlock()

	// A connection that is cut leaves the last will: the client hears that the
	// device is gone.
	_ = s.Close()
	if err := <-served; !errors.Is(err, server.ErrClosed) {
		t.Error(err)
	}
	<-s.Done()
	select {
	case <-c.Disconnected():
	case <-t.Context().Done():
		t.Error("the client did not hear that the device is gone")
	}
	_ = c.Close()

	// The switches for subscriptions and logins.
	b.Refuse = func(topic string) bool { return strings.Contains(topic, "/info") }
	if _, err := adsmqtt.Discover(t.Context(), cfg, 50*time.Millisecond); err == nil {
		t.Error("a refused subscription is no error")
	}
	b.Refuse = nil
	b.Login = func(*packets.ConnectPacket) byte { return packets.ErrRefusedNotAuthorised }
	if _, err := adsmqtt.Dial(t.Context(), cfg); err == nil {
		t.Error("a refused login is no error")
	}
	b.Mu.Lock()
	logins := len(b.Logins)
	b.Mu.Unlock()
	if logins < 3 {
		t.Error(logins)
	}
}
