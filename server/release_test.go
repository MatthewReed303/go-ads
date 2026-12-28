// SPDX-License-Identifier: MIT

package server_test

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// Everything that a client can hold at a device without a router is gone there when the
// client gives it back, one by one, with a sum, with Shutdown, or by closing the
// connection: the device counts the same as the client after every step, and no sample
// comes for what was removed.
func TestReleases(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		ctx := t.Context()
		k, err := secured(t, b)
		if err != nil {
			t.Fatal(err)
		}
		d := k.Device(plc)
		var samples atomic.Int32
		count := func(client.Sample) { samples.Add(1) }
		request := client.SubscribeRequest{Group: server.SymbolGroup, Offset: 2, Length: 2, Cycle: time.Millisecond}
		value := byte(0)
		// holds compares both sides, and checks that as many samples come for a change.
		holds := func(step string, handles, subscriptions int) {
			t.Helper()
			synctest.Wait()
			st, list := k.Stats(), b.Clients()
			var at server.ClientInfo
			if len(list) > 1 {
				t.Fatalf("after %s: %+v", step, list)
			}
			if len(list) == 1 {
				at = list[0]
			}
			if st.Handles != handles || st.Subscriptions != subscriptions || at.Handles != handles || at.Subscriptions != subscriptions || len(list) == 1 && at.Client != k.LocalAddr() {
				t.Errorf("after %s: the client has %d handles and %d subscriptions, the device %d and %d, want %d and %d",
					step, st.Handles, st.Subscriptions, at.Handles, at.Subscriptions, handles, subscriptions)
			}
			time.Sleep(time.Second)
			samples.Store(0)
			value++
			if err := b.SetValue("Main.rw", []byte{value, 0}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			synctest.Wait()
			if n := int(samples.Load()); n != subscriptions {
				t.Errorf("after %s: %d samples for a change, with %d subscriptions", step, n, subscriptions)
			}
		}
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		holds("the first request", 0, 0)

		sub, err := d.Subscribe(ctx, request, count)
		must(err)
		holds("Subscribe", 0, 1)
		must(sub.Unsubscribe(ctx))
		holds("Unsubscribe", 0, 0)

		h, err := d.Open(ctx, "Main.rw")
		must(err)
		byHandle, err := h.Subscribe(ctx, client.SubscribeRequest{Cycle: time.Millisecond}, count)
		must(err)
		holds("Open and Handle.Subscribe", 1, 1)
		must(byHandle.Unsubscribe(ctx))
		must(h.Close(ctx))
		holds("Handle.Close", 0, 0)

		opened, err := d.SumOpen(ctx, []string{"Main.rw", "Main.nope", "Main.ro"})
		must(err)
		if opened[0].Err != nil || opened[2].Err != nil {
			t.Fatal(opened)
		}
		code(t, "a symbol that is not there", opened[1].Err, adscodec.CodeSymbolNotFound)
		holds("SumOpen", 2, 0)
		closed, err := d.SumClose(ctx, []*client.Handle{opened[0].Handle, opened[2].Handle})
		must(err)
		for _, r := range closed {
			must(r.Err())
		}
		holds("SumClose", 0, 0)

		wrong := request
		wrong.Group = 1
		added, err := d.SumSubscribe(ctx, []client.SubscribeItem{{SubscribeRequest: request, Handler: count}, {SubscribeRequest: wrong, Handler: count}, {SubscribeRequest: request, Handler: count}})
		must(err)
		if added[0].Err != nil || added[2].Err != nil {
			t.Fatal(added)
		}
		code(t, "a group that is not there", added[1].Err, adscodec.CodeInvalidIndexGroup)
		holds("SumSubscribe", 0, 2)
		removed, err := d.SumUnsubscribe(ctx, []*client.Subscription{added[0].Subscription, added[2].Subscription})
		must(err)
		for _, r := range removed {
			must(r.Err())
		}
		holds("SumUnsubscribe", 0, 0)

		// Shutdown removes the subscriptions before the connection ends.
		for range 2 {
			_, err := d.Open(ctx, "Main.rw")
			must(err)
			_, err = d.Subscribe(ctx, request, count)
			must(err)
		}
		holds("two of each", 2, 2)
		before := b.Stats()
		must(k.Shutdown(ctx))
		<-k.Done()
		synctest.Wait()
		after := b.Stats()
		if list := b.Clients(); len(list) != 0 || after.Connections != 0 || after.Memory != 0 || after.Requests != before.Requests+2 {
			t.Errorf("after Shutdown: %+v, %+v; %d requests, want one for each subscription", list, after, after.Requests-before.Requests)
		}
		if st := k.Stats(); st.Subscriptions != 0 || st.Pending != 0 || st.Memory != 0 {
			t.Errorf("after Shutdown: %+v", st)
		}

		// Close tells the device nothing: the end of the connection releases it all.
		k, err = secured(t, b)
		must(err)
		d = k.Device(plc)
		_, err = d.Open(ctx, "Main.rw")
		must(err)
		_, err = d.Subscribe(ctx, request, count)
		must(err)
		holds("the second connection", 1, 1)
		before = b.Stats()
		must(k.Close())
		<-k.Done()
		synctest.Wait()
		after = b.Stats()
		if list := b.Clients(); len(list) != 0 || after.Connections != 0 || after.Memory != 0 || after.Requests != before.Requests {
			t.Errorf("after Close: %+v, %+v", list, after)
		}
		samples.Store(0)
		must(b.SetValue("Main.rw", []byte{99, 0}))
		time.Sleep(time.Second)
		if n := samples.Load(); n != 0 || after.Notifications != b.Stats().Notifications {
			t.Errorf("%d samples after Close", n)
		}
	})
}
