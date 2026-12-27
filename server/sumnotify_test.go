// SPDX-License-Identifier: MIT

package server_test

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

func TestSumSubscribe(t *testing.T) {
	limits := server.WithLimits(server.Limits{SumItems: 4, Subscriptions: 3})
	run(t, []server.Option{limits}, func(t *testing.T, b *bench) {
		d, ctx := dial(t, b), t.Context()
		got := make(chan client.Sample, 9)
		item := func(offset uint32) client.SubscribeItem {
			return client.SubscribeItem{SubscribeRequest: client.SubscribeRequest{Group: server.SymbolGroup, Offset: offset, Length: 2, Cycle: 10 * time.Millisecond}, Handler: func(s client.Sample) { got <- s }}
		}
		made, err := d.SumSubscribe(ctx, []client.SubscribeItem{item(0), item(1000), item(2), item(4)})
		if err != nil || !errors.Is(made[1].Err, adscodec.CodeInvalidIndexOffset) || made[0].Err != nil || made[2].Err != nil || made[3].Err != nil {
			t.Fatal(made, err)
		}
		time.Sleep(time.Second)
		if len(got) != 3 {
			t.Error(len(got), "first samples")
		}
		if err := b.SetValue("Main.rw", []byte{7, 8}); err != nil {
			t.Error(err)
		}
		time.Sleep(time.Second)
		if len(got) != 4 {
			t.Error(len(got), "samples after a change")
		}
		// The limit is for each of them.
		more, err := d.SumSubscribe(ctx, []client.SubscribeItem{item(0)})
		if err != nil || !errors.Is(more[0].Err, adscodec.CodeNoMoreHandles) {
			t.Error(more, err)
		}
		ended, err := d.SumUnsubscribe(ctx, []*client.Subscription{made[0].Subscription, made[2].Subscription, made[3].Subscription})
		if err != nil || ended[0].Err() != nil || ended[1].Err() != nil || ended[2].Err() != nil {
			t.Error(ended, err)
		}
		synctest.Wait()

		one, _ := adscodec.AddNotificationRequest{Group: server.SymbolGroup, Length: 2, Mode: adscodec.TransOnChange}.Append(nil)
		for name, c := range map[string]struct {
			group, n uint32
			length   int
			data     []byte
			want     adscodec.ReturnCode
		}{
			"add nothing":           {adscodec.GroupSumAddNotification, 0, 100, nil, adscodec.CodeInvalidSize},
			"add, no room":          {adscodec.GroupSumAddNotification, 1, 7, one, adscodec.CodeInvalidSize},
			"add too many":          {adscodec.GroupSumAddNotification, 5, 100, nil, adscodec.CodeInvalidSize},
			"add, without reserved": {adscodec.GroupSumAddNotification, 1, 8, one[:24], adscodec.CodeInvalidSize},
			"delete nothing":        {adscodec.GroupSumDeleteNotification, 0, 100, nil, adscodec.CodeInvalidSize},
			"delete, no room":       {adscodec.GroupSumDeleteNotification, 1, 3, make([]byte, 4), adscodec.CodeInvalidSize},
			"delete, half a handle": {adscodec.GroupSumDeleteNotification, 1, 4, make([]byte, 2), adscodec.CodeInvalidSize},
		} {
			_, err := d.ReadWrite(ctx, c.group, c.n, c.length, c.data)
			code(t, name, err, c.want)
		}
		unknown, err := d.ReadWrite(ctx, adscodec.GroupSumDeleteNotification, 1, 4, []byte{99, 0, 0, 0})
		if results, perr := adscodec.ParseSumWriteAnswer(unknown, 1); err != nil || perr != nil || results[0].Code != adscodec.CodeInvalidNotifyHandle {
			t.Error(results, err, perr)
		}
	})
}
