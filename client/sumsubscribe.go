// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"fmt"

	"github.com/otfabric/go-ads/adscodec"
)

// SubscribeItem is one subscription for [Device.SumSubscribe].
type SubscribeItem struct {
	SubscribeRequest
	Handler func(Sample) // of this subscription; see [Device.Subscribe]
}

// SubscribeResult is a subscription, or the reason why there is none.
type SubscribeResult struct {
	Subscription *Subscription // nil when Err is not
	Err          error
}

// SumSubscribe adds several subscriptions with one command (0xF085). The results
// are in the order of the items, and each subscription is as one of
// [Device.Subscribe].
//
// An item that the device refuses has an error of its own, and does not undo the
// others. An error of SumSubscribe is for all of them: the client then has none.
// With [ErrOutcomeUnknown], the device may have them and send samples until the
// connection ends, which are dropped.
//
// More items than [Limits].SumItems or [Limits].Subscriptions allow give
// [ErrLimit], and nothing is sent. TwinCAT 2 is reported not to have the
// command and to answer with [adscodec.CodeServiceNotSupported]. The client does
// not add the subscriptions one by one instead.
func (d *Device) SumSubscribe(ctx context.Context, items []SubscribeItem) ([]SubscribeResult, error) {
	const op = "sum subscribe"
	if len(items) == 0 {
		return nil, nil
	}
	subs := make([]*Subscription, len(items))
	wire := make([]adscodec.AddNotificationRequest, len(items))
	for i, item := range items {
		r, w, err := item.prepare(item.Handler)
		if err != nil {
			return nil, fmt.Errorf("%s %s: item %d: %w", op, d.addr, i, err)
		}
		subs[i], wire[i] = d.c.newSubscription(r, item.Handler), w
	}
	out := make([]SubscribeResult, len(items))
	n, answer := len(items), 8*uint64(len(items))
	refused := 0
	err := d.subscribing(ctx, n, func(ctx context.Context) error {
		_, err := d.sumRequest(ctx, op, adscodec.GroupSumAddNotification, n, adscodec.AddNotificationLen*uint64(n), func(b []byte) ([]byte, error) {
			return adscodec.AppendSumAddNotificationRequest(b, wire)
		}, answer, func(r *call, data []byte) error {
			b, err := adscodec.ParseCounted(data)
			if err != nil {
				return r.invalid(err)
			}
			results, err := adscodec.ParseSumHandles(b, n)
			if err != nil {
				return r.invalid(err)
			}
			var made []*Subscription
			var handles []uint32
			for i, result := range results {
				if out[i].Err = result.Err(); out[i].Err == nil {
					out[i].Subscription = subs[i]
					made, handles = append(made, subs[i]), append(handles, result.Handle)
				}
			}
			refused = n - len(made)
			return d.c.subscribed(r, made, handles)
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	d.c.releaseSubscriptions(refused)
	return out, nil
}

// SumUnsubscribe ends several subscriptions with one command (0xF086), as
// [Subscription.Unsubscribe] does for one. All of them end here in any case. The
// results are in the order of the subscriptions, and one that is nil or has
// ended before has no error.
//
// An error, of an item or of SumUnsubscribe, means that the device may go on
// sending; the samples are dropped.
//
// More subscriptions than [Limits].SumItems, or one of another device or client,
// give an error, and nothing ends.
func (d *Device) SumUnsubscribe(ctx context.Context, subs []*Subscription) ([]adscodec.SumResult, error) {
	const op = "sum unsubscribe"
	if limit := d.c.cfg.limits.SumItems; len(subs) > limit {
		return nil, fmt.Errorf("%s %s: %w: %w: %d items, a sum command has %d", op, d.addr, ErrNotSent, ErrLimit, len(subs), limit)
	}
	for i, s := range subs {
		if s != nil && (s.c != d.c || s.key.source != d.addr) {
			return nil, fmt.Errorf("%s %s: item %d: %w: a subscription of another device or client", op, d.addr, i, ErrNotSent)
		}
	}
	var g generation // of all of them: a restart ends those from before
	var handles []uint32
	var at []int
	for i, s := range subs {
		if s == nil || !s.detach(nil, nil) {
			continue
		}
		g = s.of
		handles, at = append(handles, s.key.handle), append(at, i)
	}
	out := make([]adscodec.SumResult, len(subs))
	if len(handles) == 0 {
		return out, nil
	}
	known := d.c.holdPruning(g, d.addr)
	got, err := d.sum(g.in(ctx), op, adscodec.GroupSumDeleteNotification, len(handles), 4*uint64(len(handles)), func(b []byte) ([]byte, error) {
		return adscodec.AppendSumDeleteNotificationRequest(b, handles), nil
	}, 4*uint64(len(handles)), func(b []byte) ([]adscodec.SumResult, error) {
		return adscodec.ParseSumWriteAnswer(b, len(handles))
	})
	known(true)
	if errors.Is(err, ErrRestarted) {
		err, got = nil, make([]adscodec.SumResult, len(handles))
	}
	for i, place := range at {
		if err != nil {
			d.c.changed(err)
			continue
		}
		out[place] = got[i]
		d.c.changed(got[i].Err())
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}
