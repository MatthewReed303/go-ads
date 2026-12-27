// SPDX-License-Identifier: MIT

package server_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// The application changes areas, bits, a VARIANT and the program while clients read,
// write and subscribe to them. What is torn or wrong shows here, and a race with -race.
func TestChangesDuringRequests(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		if err := b.AddTypes(adscodec.DataType{Name: adscodec.VariantType, DataType: 65, Size: 24}); err != nil {
			t.Fatal(err)
		}
		if err := b.AddSymbol(server.Symbol{Name: "M.v", Type: adscodec.VariantType, Writable: true}); err != nil {
			t.Fatal(err)
		}
		if err := b.AddArea(adscodec.GroupOutput, 8, true); err != nil {
			t.Fatal(err)
		}
		d, ctx := dial(t, b), t.Context()
		word, bit := adscodec.Address{Group: adscodec.GroupOutput, Offset: 0x3E800, Size: 4}, adscodec.Address{Group: adscodec.GroupOutputBit, Offset: 8*0x3E800 + 32, Size: 1}
		same := func(p []byte) bool { return len(p) == 4 && p[0] == p[1] && p[1] == p[2] && p[2] == p[3] }

		item := func(a adscodec.Address, check func([]byte) bool) client.SubscribeItem {
			return client.SubscribeItem{SubscribeRequest: client.SubscribeRequest{Group: a.Group, Offset: a.Offset, Length: a.Size, Mode: adscodec.TransOnChange, Cycle: time.Millisecond, QueueSamples: 1000}, Handler: func(s client.Sample) {
				if !check(s.Data) {
					t.Errorf("a sample of %#x: %x", a.Group, s.Data)
				}
			}}
		}
		var wg sync.WaitGroup
		const rounds = 100
		repeat := func(what string, f func(i int) error) {
			wg.Go(func() {
				for i := range rounds {
					if err := f(i); err != nil {
						t.Errorf("%s, round %d: %v", what, i, err)
						return
					}
				}
			})
		}
		texts := []adscodec.Variant{{Type: "STRING(3)", Value: "abc"}, {Type: "STRING(9)", Value: "defghijkl"}}
		repeat("set an area", func(i int) error { return b.SetValueAt(word, []byte{byte(i), byte(i), byte(i), byte(i)}) })
		repeat("set a bit", func(i int) error { return b.SetValueAt(bit, []byte{byte(i % 2)}) })
		repeat("set a VARIANT", func(i int) error { return b.SetVariant("M.v", texts[i%2]) })
		repeat("change the program", func(i int) error {
			return b.AddSymbol(server.Symbol{Name: fmt.Sprintf("M.new%d", i), Type: "INT"})
		})
		repeat("read an area", func(int) error {
			got, err := d.Read(ctx, word.Group, word.Offset, 4)
			if err == nil && !same(got) {
				err = fmt.Errorf("torn: %x", got)
			}
			return err
		})
		repeat("write bits and an area", func(i int) error {
			results, err := d.SumWrite(ctx, []adscodec.WriteRequest{wr(bit.Group, bit.Offset+1, []byte{byte(i % 2)}), wr(word.Group, word.Offset, []byte{9, 9, 9, 9})})
			for _, r := range results {
				if err == nil {
					err = r.Err()
				}
			}
			return err
		})
		repeat("read a VARIANT", func(int) error {
			got, err := d.ReadWrite(ctx, adscodec.GroupValueByName, 0, 1000, []byte("M.v$\x00"))
			if err != nil {
				return err
			}
			v, err := (*adscodec.Types)(nil).DecodeVariant(got)
			if err == nil && v != (adscodec.Variant{}) && v != texts[0] && v != texts[1] {
				err = fmt.Errorf("torn: %+v", v)
			}
			return err
		})
		repeat("subscribe", func(int) error {
			made, err := d.SumSubscribe(ctx, []client.SubscribeItem{item(word, same), item(bit, func(p []byte) bool { return len(p) == 1 && p[0] <= 1 })})
			if err != nil {
				return err
			}
			var subs []*client.Subscription
			for _, m := range made {
				if m.Err != nil {
					return m.Err
				}
				subs = append(subs, m.Subscription)
			}
			_, err = d.SumUnsubscribe(ctx, subs)
			return err
		})
		wg.Wait()
		for _, c := range b.Clients() {
			if c.Subscriptions != 0 {
				t.Errorf("%+v", c)
			}
		}
		if s := b.Stats(); s.Malformed != 0 {
			t.Errorf("%+v", s)
		}
	})
}
