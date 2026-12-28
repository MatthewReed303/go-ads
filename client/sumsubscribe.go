// SPDX-License-Identifier: MIT

package client

import (
	"cmp"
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
// command and to answer with [adscodec.CodeServiceNotSupported]. Only
// [WithSingleRequests] makes the client add the subscriptions one by one instead.
//
// A sample that arrives before the answer waits for it. It is dropped when there are more
// than 1 MiB of them, or when the connection had a notification with the same number before:
// it can be a late one of that. Such a sample counts as unmatched in [Stats].
func (d *Device) SumSubscribe(ctx context.Context, items []SubscribeItem) ([]SubscribeResult, error) {
	const op = "sum subscribe"
	if len(items) == 0 {
		return nil, nil
	}
	if d.c.cfg.single {
		return d.subscribeEach(ctx, op, items)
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

// subscribeEach is SumSubscribe with [WithSingleRequests]. Every item has its own error.
func (d *Device) subscribeEach(ctx context.Context, op string, items []SubscribeItem) ([]SubscribeResult, error) {
	if limit := d.c.cfg.limits.SumItems; len(items) > limit {
		return nil, fmt.Errorf("%s %s: %w: %w: %d items, at most %d", op, d.addr, ErrNotSent, ErrLimit, len(items), limit)
	}
	subs := make([]*Subscription, len(items))
	wire := make([][]byte, len(items))
	for i, item := range items {
		r, w, err := item.prepare(item.Handler)
		if err == nil {
			if wire[i], err = w.Append(nil); err != nil {
				err = fmt.Errorf("%w: %w", ErrNotSent, err)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("%s %s: item %d: %w", op, d.addr, i, err)
		}
		subs[i] = d.c.newSubscription(r, item.Handler)
	}
	// All are taken at once, so that a limit is met before anything is sent.
	if err := d.c.takeSubscriptions(len(items)); err != nil {
		return nil, fmt.Errorf("%s %s: %w: %w", op, d.addr, ErrNotSent, err)
	}
	out := make([]SubscribeResult, len(items))
	var stop, kept error
	for i, s := range subs {
		if stop != nil {
			out[i].Err = &skipped{stop}
			d.c.releaseSubscriptions(1)
			continue
		}
		unknown, err := d.addTaken(ctx, 1, func(ctx context.Context) error {
			if err := d.c.open(); err != nil { // Shutdown waits for this function
				return fmt.Errorf("%w: %w", ErrNotSent, err)
			}
			return d.adding(s, wire[i])(ctx)
		})
		if err == nil {
			out[i].Subscription = s
			continue
		}
		kept = cmp.Or(kept, unknown)
		out[i].Err = fmt.Errorf("subscribe %s: %w", d.addr, err)
		if _, ok := errors.AsType[adscodec.ReturnCode](err); !ok || errors.Is(err, ErrOutcomeUnknown) {
			stop = out[i].Err
		}
	}
	d.c.changed(kept)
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
	got, err := d.deleteAll(g.in(ctx), op, handles)
	known(true)
	if errors.Is(err, ErrRestarted) {
		err, got = nil, make([]adscodec.SumResult, len(handles))
	}
	some, _ := errors.AsType[*ItemsError](err)
	for i, place := range at {
		switch {
		case some != nil:
			d.c.changed(some.Errors[i])
		case err != nil:
			d.c.changed(err)
		default:
			out[place] = got[i]
			d.c.changed(got[i].Err())
		}
	}
	if err != nil {
		return nil, itemsAt(err, at, len(subs))
	}
	return out, nil
}

func (d *Device) deleteAll(ctx context.Context, op string, handles []uint32) ([]adscodec.SumResult, error) {
	if d.c.cfg.single {
		return d.eachChange(ctx, op, len(handles), func(ctx context.Context, i int) ([]byte, error) {
			return nil, d.empty(ctx, "unsubscribe", adscodec.CmdDeleteNotification, raw(adscodec.AppendHandle(nil, handles[i])))
		})
	}
	return d.sum(ctx, op, adscodec.GroupSumDeleteNotification, len(handles), 4*uint64(len(handles)), func(b []byte) ([]byte, error) {
		return adscodec.AppendSumDeleteNotificationRequest(b, handles), nil
	}, 4*uint64(len(handles)), func(b []byte) ([]adscodec.SumResult, error) {
		return adscodec.ParseSumWriteAnswer(b, len(handles))
	})
}
