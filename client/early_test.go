// SPDX-License-Identifier: MIT

package client

import (
	"encoding/binary"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

func (d *device) samples(handle uint32, values ...byte) {
	d.t.Helper()
	var all []adscodec.Sample
	for _, v := range values {
		all = append(all, adscodec.Sample{Time: time.Unix(1, 0), Handle: handle, Data: []byte{v}})
	}
	b, err := adscodec.AppendNotification(nil, all)
	if err != nil {
		d.t.Fatal(err)
	}
	d.send(ams.Header{Target: localAddr, Source: plcAddr, Command: adscodec.CmdNotification, StateFlags: adscodec.FlagCommand}, b)
	synctest.Wait()
}

// adding subscribes, and returns the request for that and where the outcome comes.
func adding(t *testing.T, c *Client, d *device, got chan byte) (ams.Header, chan *Subscription) {
	t.Helper()
	made := make(chan *Subscription, 1)
	go func() {
		s, _ := c.Device(plcAddr).Subscribe(t.Context(), SubscribeRequest{Length: 1}, func(s Sample) { got <- s.Data[0] })
		made <- s
	}()
	h, _ := d.next()
	if h.Command != adscodec.CmdAddNotification {
		t.Fatalf("%+v", h)
	}
	return h, made
}

func all(got chan byte) (s []byte) {
	synctest.Wait()
	for len(got) > 0 {
		s = append(s, <-got)
	}
	return s
}

func handle(n uint32) []byte { return ok(binary.LittleEndian.AppendUint32(nil, n)...) }

func TestSampleBeforeTheAnswer(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		d.samples(7, 9) // nobody asked for anything
		one, two := make(chan byte, 10), make(chan byte, 10)
		h, made := adding(t, c, d, one)
		g, other := adding(t, c, d, two)
		d.samples(7, 1, 2)
		d.samples(8, 3)
		d.samples(5, 4) // of nobody
		d.send(answerTo(g), handle(8))
		d.samples(7, 5)
		d.send(answerTo(h), handle(7))
		d.samples(7, 6)
		first := <-made
		<-other
		if a, b := all(one), all(two); string(a) != "\x01\x02\x05\x06" || string(b) != "\x03" {
			t.Errorf("%x and %x", a, b)
		}
		if s := c.Stats(); s.Unmatched != 2 || s.Memory != 0 {
			t.Errorf("%+v", s)
		}
		// The number comes again: what is there before the answer can be a late one of the first.
		go func() { r, _ := d.next(); d.send(answerTo(r), ok()) }()
		if err := first.Unsubscribe(t.Context()); err != nil {
			t.Error(err)
		}
		h, made = adding(t, c, d, one)
		d.samples(7, 1)
		d.send(answerTo(h), handle(7))
		<-made
		d.samples(7, 2)
		if a := all(one); string(a) != "\x02" {
			t.Errorf("%x", a)
		}
		// Refused, and what waited is gone.
		h, made = adding(t, c, d, one)
		d.samples(20, 1)
		d.send(answerTo(h), number(uint32(adscodec.CodeInvalidIndexGroup)))
		if s := <-made; s != nil {
			t.Error("subscribed")
		}
		h, made = adding(t, c, d, one)
		d.send(answerTo(h), handle(20))
		<-made
		if a, s := all(one), c.Stats(); len(a) != 0 || s.Unmatched != 4 || s.Memory != 0 {
			t.Errorf("%x, %+v", a, s)
		}
	})
}

func TestSampleBeforeTheAnswerOfSeveral(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		got := make(chan byte, 10)
		items := ignored(2)
		items[1].Handler = func(s Sample) { got <- s.Data[0] }
		go func() {
			h, _ := d.next()
			b, _ := adscodec.AppendNotification(nil, []adscodec.Sample{{Handle: 4, Data: []byte{1}}})
			d.notifyRaw(b)
			d.send(answerTo(h), counted(adscodec.AppendSumHandles(nil, []adscodec.SumHandle{{Handle: 3}, {Handle: 4}})...))
		}()
		if _, err := c.Device(plcAddr).SumSubscribe(t.Context(), items); err != nil {
			t.Fatal(err)
		}
		if a := all(got); string(a) != "\x01" {
			t.Errorf("%x", a)
		}
	})
}

// What waits has limits, and a device that restarted has other numbers.
func TestSampleBeforeTheAnswerLimits(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		key := subKey{plcAddr, 7}
		keep := func(size int) bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.keepLocked(key, adscodec.Sample{Data: make([]byte, size)})
		}
		done := c.expect(plcAddr)
		if !keep(maxEarly-sampleOverhead) || keep(0) {
			t.Error("more than the limit, or less")
		}
		c.restarted(plcAddr.NetID)
		if s := c.Stats(); s.Unmatched != 1 || s.Memory != 0 {
			t.Errorf("%+v", s)
		}
		c.mu.Lock()
		for i := range uint32(maxUsed) {
			c.early.used[subKey{plcAddr, 100 + i}] = true
		}
		c.mu.Unlock()
		if keep(1) {
			t.Error("kept, and nobody knows if the number is a new one")
		}
		got := make(chan byte, 10)
		h, made := adding(t, c, d, got)
		d.send(answerTo(h), handle(7))
		<-made
		done()
		d.samples(7, 1)
		if a := all(got); string(a) != "\x01" || len(c.early.used) != maxUsed || len(c.early.adding) != 0 {
			t.Errorf("%x, %d, %v", a, len(c.early.used), c.early.adding)
		}
	})
	run(t, []Option{WithLimits(Limits{Memory: 1 << 12})}, func(t *testing.T, c *Client, _ *device) {
		defer c.expect(plcAddr)()
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.keepLocked(subKey{plcAddr, 7}, adscodec.Sample{Data: make([]byte, 1<<12)}) {
			t.Error("more than the memory of the client")
		}
	})
}

// The answer can come at the moment when the client ends.
func TestAnswerAfterTheEnd(t *testing.T) {
	run(t, nil, func(t *testing.T, c *Client, _ *device) {
		_ = c.Close()
		r := &call{target: plcAddr}
		r.started.Store(true)
		err := c.subscribed(r, []*Subscription{c.newSubscription(SubscribeRequest{}, func(Sample) {})}, []uint32{7})
		want(t, err, ErrClosed, ErrOutcomeUnknown)
		if n := len(c.subs); n != 0 {
			t.Errorf("%d subscriptions", n)
		}
	})
}
