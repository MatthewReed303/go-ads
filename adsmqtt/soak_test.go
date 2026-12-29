// SPDX-License-Identifier: MIT

//go:build soak

// Run with `make soak`, in a workspace with the core of this commit: internal/soak is in
// no release that go.mod names.

package adsmqtt_test

import (
	"encoding/binary"
	"errors"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adsmqtt"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/soak"
	"github.com/otfabric/go-ads/server"
)

// One device on the broker for the whole run. In every round clients come, write, read
// back, subscribe and go, and then the broker drops everybody: the device comes back, and
// a session with it. After the round nothing of the clients is left.
func TestSoakMQTT(t *testing.T) {
	const guests = 4
	b := startBroker(t)
	guest := func(g int) ams.NetID { return ams.NetID{192, 0, 2, byte(100 + g), 1, 1} }
	var opts []server.Option
	for g := range guests {
		opts = append(opts, server.WithPeer(guest(g)))
	}
	s, _ := serve(t, b.config(plcID), opts...)
	for g := range guests {
		if err := s.AddSymbol(server.Symbol{Name: "Cells." + string(rune('a'+g)), Type: "DINT", Writable: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddSymbol(server.Symbol{Name: "Main.count", Type: "UDINT"}); err != nil {
		t.Fatal(err)
	}
	b.online(t)
	long, err := adsmqtt.DialSession(t.Context(), b.config(clientID), client.Reconnect{MinWait: 10 * time.Millisecond, MaxWait: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = long.Close(); <-long.Done() })
	var heard, gaps atomic.Uint64
	if _, err := long.Subscribe(t.Context(), plc, "Main.count", client.SubscribeRequest{Cycle: time.Millisecond}, func(u client.Update) {
		if u.Gap != nil {
			gaps.Add(1)
			return
		}
		now := uint64(binary.LittleEndian.Uint32(u.Sample.Data))
		if before := heard.Swap(now); now < before {
			t.Errorf("the session heard %d after %d", now, before)
		}
	}); err != nil {
		t.Fatal(err)
	}
	count := uint32(0)
	next := func() {
		t.Helper()
		count++
		if err := s.SetValue("Main.count", binary.LittleEndian.AppendUint32(nil, count)); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the number at the session", func() bool { return heard.Load() == uint64(count) })
	}
	soak.Run(t, func(t *testing.T, seed uint64) uint64 {
		var done atomic.Uint64
		var wg sync.WaitGroup
		for g := range guests {
			random := rand.New(rand.NewPCG(seed, uint64(g)))
			wg.Go(func() {
				ctx, name := t.Context(), "Cells."+string(rune('a'+g))
				c, err := adsmqtt.Dial(ctx, b.config(guest(g)))
				if err != nil {
					t.Error("dial: ", err)
					return
				}
				defer func() { _ = c.Close(); <-c.Done() }()
				d := c.Device(plc)
				place, err := d.Symbol(ctx, name)
				if err != nil {
					t.Error(err)
					return
				}
				for range 25 {
					want := int32(random.Uint32() | 1)
					if err := client.Write(ctx, d, name, want); err != nil {
						t.Error("write: ", err)
						return
					}
					if got, err := client.Read[int32](ctx, d, name); err != nil || got != want {
						t.Errorf("%s is %d and not %d: %v", name, got, want, err)
						return
					}
					done.Add(2)
				}
				first := make(chan struct{})
				var once sync.Once
				sub, err := d.Subscribe(ctx, client.SubscribeRequest{Group: place.Group, Offset: place.Offset, Length: 4, Cycle: time.Millisecond}, func(client.Sample) { once.Do(func() { close(first) }) })
				if err != nil {
					t.Error("subscribe: ", err)
					return
				}
				<-first
				if random.IntN(2) == 0 { // the others go with their subscription
					if err := sub.Unsubscribe(ctx); err != nil {
						t.Error("unsubscribe: ", err)
					}
				}
				if st := c.Stats(); st.Malformed != 0 || st.Pending != 0 || st.SamplesLost != 0 {
					t.Errorf("guest %d: %+v", g, st)
				}
			})
		}
		wg.Wait()
		next()
		before := gaps.Load()
		first, err := long.Client()
		if err != nil {
			t.Fatal(err)
		}
		b.Cut()
		eventually(t, "the gap at the session", func() bool { return gaps.Load() == before+1 })
		<-first.Done()
		if err := first.Err(); !errors.Is(err, client.ErrConnectionLost) {
			t.Error(err)
		}
		next()
		eventually(t, "the device with the session alone", func() bool {
			list, st := s.Clients(), s.Stats()
			return len(list) == 1 && list[0].Client.NetID == clientID && list[0].Subscriptions == 1 && st.Connections == 1 && st.Handlers == 0
		})
		if st := s.Stats(); st.Malformed != 0 || st.Panics != 0 || st.Faults != 0 {
			t.Errorf("the device: %+v", st)
		}
		// The broker of the tests keeps every message.
		b.Mu.Lock()
		b.Seen, b.Logins = nil, nil
		b.Mu.Unlock()
		return done.Load() + 2
	})
}
