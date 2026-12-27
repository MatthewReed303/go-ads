// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

func ignored(n int) []SubscribeItem {
	items := make([]SubscribeItem, n)
	for i := range items {
		items[i] = SubscribeItem{SubscribeRequest{Group: 0x4020, Offset: uint32(i), Length: 1}, func(Sample) {}}
	}
	return items
}

// sumSubscribe adds n subscriptions with the handles 7, 8 and so on.
func sumSubscribe(t *testing.T, c *Client, d *device, n int) []*Subscription {
	t.Helper()
	go func() {
		h, _ := d.next()
		results := make([]adscodec.SumHandle, n)
		for i := range results {
			results[i].Handle = 7 + uint32(i)
		}
		d.send(answerTo(h), counted(adscodec.AppendSumHandles(nil, results)...))
	}()
	got, err := c.Device(plcAddr).SumSubscribe(t.Context(), ignored(n))
	if err != nil {
		t.Fatal(err)
	}
	subs := make([]*Subscription, n)
	for i, r := range got {
		subs[i] = r.Subscription
	}
	return subs
}

func TestSumSubscribe(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		dev, ctx := c.Device(plcAddr), t.Context()
		first, third := make(chan Sample, 1), make(chan Sample, 1)
		items := ignored(3)
		items[0].Handler = func(s Sample) { first <- s }
		items[2].Handler = func(s Sample) { third <- s }
		go func() {
			h, b := d.next()
			if h.Command != adscodec.CmdReadWrite || len(b) != 16+3*40 || !bytes.Equal(b[:16], []byte{0x85, 0xF0, 0, 0, 3, 0, 0, 0, 24, 0, 0, 0, 120, 0, 0, 0}) {
				t.Errorf("%+v %x", h, b)
			}
			d.send(answerTo(h), counted(adscodec.AppendSumHandles(nil, []adscodec.SumHandle{{Handle: 7}, {Code: adscodec.CodeInvalidIndexGroup}, {Handle: 9}})...))
			// The first samples are right behind the answer.
			samples, _ := adscodec.AppendNotification(nil, []adscodec.Sample{{Handle: 7, Data: []byte{1}}, {Handle: 9, Data: []byte{3}}})
			d.notifyRaw(samples)
		}()
		got, err := dev.SumSubscribe(ctx, items)
		if err != nil || len(got) != 3 || got[1].Subscription != nil || !errors.Is(got[1].Err, adscodec.CodeInvalidIndexGroup) || got[0].Err != nil || got[2].Err != nil {
			t.Fatal(got, err)
		}
		if a, b := <-first, <-third; a.Data[0] != 1 || b.Data[0] != 3 {
			t.Error(a, b)
		}
		if n := c.Stats().Subscriptions; n != 2 {
			t.Error(n, "subscriptions")
		}
		// One of three has ended, and one is nil: the command is for what is left.
		go func() { h, _ := d.next(); d.send(answerTo(h), ok()) }()
		if err := got[0].Subscription.Unsubscribe(ctx); err != nil {
			t.Error(err)
		}
		go func() {
			h, b := d.next()
			if !bytes.Equal(b, []byte{0x86, 0xF0, 0, 0, 1, 0, 0, 0, 4, 0, 0, 0, 4, 0, 0, 0, 9, 0, 0, 0}) {
				t.Errorf("%x", b)
			}
			d.send(answerTo(h), counted(0x14, 7, 0, 0))
		}()
		subs := []*Subscription{got[0].Subscription, nil, got[2].Subscription}
		ended, err := dev.SumUnsubscribe(ctx, subs)
		if err != nil || len(ended) != 3 || ended[0].Err() != nil || ended[1].Err() != nil || !errors.Is(ended[2].Err(), adscodec.CodeInvalidNotifyHandle) {
			t.Error(ended, err)
		}
		if err := subs[2].Wait(ctx); err != nil {
			t.Error(err)
		}
		// Nothing is left to do, and nothing is sent.
		if ended, err := dev.SumUnsubscribe(ctx, subs); err != nil || len(ended) != 3 {
			t.Error(ended, err)
		}
		if got, err := dev.SumSubscribe(ctx, nil); got != nil || err != nil {
			t.Error(got, err)
		}
		if n := c.Stats().Subscriptions; n != 0 {
			t.Error(n, "subscriptions")
		}
		// The device may still have the one it did not end.
		want(t, c.Shutdown(ctx), adscodec.CodeInvalidNotifyHandle)
	})
}

func TestSumSubscribeFails(t *testing.T) {
	run(t, []Option{WithLimits(Limits{SumItems: 3, Subscriptions: 4})}, func(t *testing.T, c *Client, d *device) {
		dev, ctx := c.Device(plcAddr), t.Context()
		subs := sumSubscribe(t, c, d, 2)
		bad, late := ignored(2), ignored(1)
		bad[1].Handler = nil
		late[0].Cycle = time.Hour
		for name, items := range map[string][]SubscribeItem{"no handler": bad, "too slow": late, "items": ignored(4), "subscriptions": ignored(3)} {
			got, err := dev.SumSubscribe(ctx, items)
			if got != nil || !errors.Is(err, ErrNotSent) {
				t.Errorf("%s: %v, %v", name, got, err)
			}
		}
		two := func(a, b uint32) []byte {
			return counted(adscodec.AppendSumHandles(nil, []adscodec.SumHandle{{Handle: a}, {Handle: b}})...)
		}
		for name, answer := range map[string][]byte{"no length": ok(1), "one result": counted(0, 0, 0, 0, 9, 0, 0, 0), "a handle twice": two(9, 9), "a handle in use": two(9, 7)} {
			go func() { h, _ := d.next(); d.send(answerTo(h), answer) }()
			got, err := dev.SumSubscribe(ctx, ignored(2))
			if got != nil || !errors.Is(err, ErrInvalidAnswer) || !errors.Is(err, ErrOutcomeUnknown) {
				t.Errorf("%s: %v, %v", name, got, err)
			}
		}
		go func() { h, _ := d.next(); d.send(answerTo(h), []byte{1, 7, 0, 0}) }()
		_, err := dev.SumSubscribe(ctx, ignored(2))
		want(t, err, adscodec.CodeServiceNotSupported)
		if s := c.Stats(); s.Subscriptions != 2 || s.Malformed != 4 {
			t.Errorf("%+v", s)
		}

		other := c.Device(ams.Addr{NetID: plcAddr.NetID, Port: 852})
		for name, end := range map[string]func() ([]adscodec.SumResult, error){
			"too many":       func() ([]adscodec.SumResult, error) { return dev.SumUnsubscribe(ctx, make([]*Subscription, 4)) },
			"another device": func() ([]adscodec.SumResult, error) { return other.SumUnsubscribe(ctx, subs) },
		} {
			if got, err := end(); got != nil || !errors.Is(err, ErrNotSent) {
				t.Errorf("%s: %v, %v", name, got, err)
			}
		}
		if n := c.Stats().Subscriptions; n != 2 {
			t.Error(n, "subscriptions after a refusal")
		}
		go func() { h, _ := d.next(); d.send(answerTo(h), []byte{1, 7, 0, 0}) }()
		_, err = dev.SumUnsubscribe(ctx, subs)
		want(t, err, adscodec.CodeServiceNotSupported)
		synctest.Wait()
		if n := c.Stats().Subscriptions; n != 0 {
			t.Error(n, "subscriptions after the end")
		}
	})
}

// A router can answer for a device that did not. The device may have the subscription then:
// nothing is counted for it, no other is added after it, and Shutdown tells.
func TestSubscribeTimeoutOfRouter(t *testing.T) {
	for code, name := range map[uint32]string{0x719: "device", 0x745: "client", 10053: "aborted", 10054: "reset", 10060: "connection"} {
		silent, codeErr := binary.LittleEndian.AppendUint32(nil, code), adscodec.ReturnCode(code)
		t.Run("one by one, "+name, func(t *testing.T) {
			run(t, []Option{WithSingleRequests(), WithLimits(Limits{Subscriptions: 4})}, func(t *testing.T, c *Client, d *device) {
				dev, ctx := c.Device(plcAddr), t.Context()
				commands := d.answers(t, append(ok(), 7, 0, 0, 0), refusal, silent)
				got, err := dev.SumSubscribe(ctx, ignored(4))
				if err != nil || len(got) != 4 || got[0].Err != nil || errors.Is(got[1].Err, ErrOutcomeUnknown) {
					t.Fatal(got, err)
				}
				want(t, got[1].Err, adscodec.CodeInvalidIndexGroup)
				want(t, got[2].Err, ErrOutcomeUnknown, codeErr)
				want(t, got[3].Err, ErrSkipped, codeErr)
				if n := len(commands()); n != 3 {
					t.Error(n, "requests, want 3")
				}
				if n := c.Stats().Subscriptions; n != 1 {
					t.Error(n, "subscriptions, want 1")
				}
				// The three without a subscription take no place of the limit.
				d.answers(t, append(ok(), 8, 0, 0, 0), append(ok(), 9, 0, 0, 0), append(ok(), 10, 0, 0, 0))
				if more, err := dev.SumSubscribe(ctx, ignored(3)); err != nil || more[2].Err != nil {
					t.Error(more, err)
				}
				done := shutdown(ctx, c)
				for range 4 { // those that the client has are removed all the same
					h, _ := d.next()
					if h.Command != adscodec.CmdDeleteNotification {
						t.Error("command", h.Command)
					}
					d.send(answerTo(h), ok())
				}
				want(t, <-done, ErrOutcomeUnknown, codeErr)
			})
		})
		for call, add := range map[string]func(context.Context, *Device) error{
			"Subscribe": func(ctx context.Context, dev *Device) error {
				_, err := dev.Subscribe(ctx, SubscribeRequest{Length: 1}, func(Sample) {})
				return err
			},
			"SumSubscribe": func(ctx context.Context, dev *Device) error {
				_, err := dev.SumSubscribe(ctx, ignored(2))
				return err
			},
		} {
			t.Run(call+", "+name, func(t *testing.T) {
				run(t, nil, func(t *testing.T, c *Client, d *device) {
					go func() { h, _ := d.next(); d.send(answerTo(h), silent) }()
					want(t, add(t.Context(), c.Device(plcAddr)), ErrOutcomeUnknown, codeErr)
					if n := c.Stats().Subscriptions; n != 0 {
						t.Error(n, "subscriptions")
					}
					want(t, c.Shutdown(t.Context()), ErrOutcomeUnknown, codeErr)
				})
			})
		}
	}
}

// A device that restarts has no subscription from before.
func TestSumUnsubscribeRestart(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		subs := sumSubscribe(t, c, d, 2)
		done := make(chan error, 1)
		go func() {
			got, err := c.Device(plcAddr).SumUnsubscribe(t.Context(), subs)
			if len(got) != 2 {
				t.Error(got)
			}
			done <- err
		}()
		d.next()
		c.restarted(plcAddr.NetID)
		if err := <-done; err != nil {
			t.Error(err)
		}
		if got, err := c.Device(plcAddr).SumUnsubscribe(t.Context(), subs); err != nil || len(got) != 2 {
			t.Error(got, err)
		}
	})
}
