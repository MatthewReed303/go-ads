// SPDX-License-Identifier: MIT

//go:build soak

// Run with `make soak`, which tests with the core of the same commit.

package adsserial

import (
	"encoding/binary"
	"errors"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adsserial/internal/soak"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/server"
)

// One device on the line for the whole run. In every round a client comes, writes, reads
// back and subscribes while frames and confirmations are lost on the line, and goes. Every
// value is the one that was written, and nothing of the client is left.
func TestSoakSerial(t *testing.T) {
	leakcheck.Check(t)
	l := newLine()
	cfg := Config{AckTimeout: 50 * time.Millisecond, Repeats: 20}
	s, err := server.New(ams.Addr{NetID: deviceID, Port: 851}, server.WithPeer(clientID))
	works(t, "server", err)
	works(t, "symbol", s.AddSymbol(server.Symbol{Name: "Main.x", Type: "DINT", Writable: true}))
	ln, err := Listen(t.Context(), l.side(0), cfg, clientID)
	works(t, "listen", err)
	served := make(chan error, 1)
	go func() { served <- s.Serve(ln) }()
	t.Cleanup(func() {
		_ = s.Close()
		if err := <-served; !errors.Is(err, server.ErrClosed) {
			t.Error(err)
		}
		<-s.Done()
	})
	soak.Run(t, func(t *testing.T, seed uint64) uint64 {
		random := rand.New(rand.NewPCG(seed, 0))
		var mu sync.Mutex
		l.set(func(_ int, b []byte) []byte { // one of 50 is lost
			mu.Lock()
			defer mu.Unlock()
			if random.IntN(50) == 0 {
				return nil
			}
			return b
		})
		values := rand.New(rand.NewPCG(seed, 1))
		ctx := t.Context()
		var c *client.Client
		var d *client.Device
		for tries := 1; ; tries++ { // the reset at the beginning can be lost: TestLostReset
			var err error
			c, err = Dial(ctx, l.side(1), cfg, local)
			works(t, "dial", err)
			d = c.Device(ams.Addr{NetID: deviceID, Port: 851})
			if _, err = d.State(ctx); err == nil {
				break
			}
			_ = c.Close()
			<-c.Done()
			if tries == 5 || !errors.Is(err, ErrNoAcknowledge) && !errors.Is(err, client.ErrTimeout) {
				t.Fatalf("the state, after %d connections: %v", tries, err)
			}
		}
		defer func() { _ = c.Close(); <-c.Done() }()
		const times = 60
		for range times {
			want := int32(values.Uint32())
			works(t, "write", client.Write(ctx, d, "Main.x", want))
			got, err := client.Read[int32](ctx, d, "Main.x")
			works(t, "read", err)
			if got != want {
				t.Fatalf("Main.x is %d and not %d", got, want)
			}
		}
		heard := make(chan int32, 1)
		sub, err := d.Subscribe(ctx, client.SubscribeRequest{Group: server.SymbolGroup, Length: 4, Cycle: time.Millisecond}, func(sm client.Sample) {
			select {
			case heard <- int32(binary.LittleEndian.Uint32(sm.Data)):
			default:
			}
		})
		works(t, "subscribe", err)
		<-heard
		works(t, "unsubscribe", sub.Unsubscribe(ctx))
		works(t, "shutdown", c.Shutdown(ctx))
		<-c.Done()
		// The line does not end: the device keeps its side of it, with nothing on it. It gives
		// the memory of a request back behind the answer.
		for end := time.Now().Add(30 * time.Second); s.Stats().Memory != 0 && time.Now().Before(end); {
			time.Sleep(time.Millisecond)
		}
		if st := s.Stats(); st.Memory != 0 || st.Malformed != 0 || st.Panics != 0 || st.Handlers != 0 {
			t.Errorf("the device: %+v", st)
		}
		for _, who := range s.Clients() {
			if who.Subscriptions != 0 || who.Handles != 0 {
				t.Errorf("%+v", who)
			}
		}
		return 2*times + 3
	})
}
