// SPDX-License-Identifier: MIT

package client

import (
	"encoding/binary"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// sample sends one sample for a notification with a number.
func (d *device) sample(from ams.Addr, handle uint32) {
	d.t.Helper()
	b, err := adscodec.AppendNotification(nil, []adscodec.Sample{{Time: time.Unix(1, 0), Handle: handle, Data: []byte{1}}})
	if err != nil {
		d.t.Fatal(err)
	}
	d.send(ams.Header{Target: localAddr, Source: from, Command: adscodec.CmdNotification, StateFlags: adscodec.FlagCommand}, b)
	synctest.Wait()
}

// deletes returns the number in the next request, which has to delete a notification.
func (d *device) deletes() (ams.Header, uint32) {
	d.t.Helper()
	h, b := d.next()
	if h.Command != adscodec.CmdDeleteNotification || len(b) != 4 {
		d.t.Fatalf("%+v %x", h, b)
	}
	return h, binary.LittleEndian.Uint32(b)
}

func (c *Client) prunedAll(t *testing.T, pruned, failed uint64) {
	t.Helper()
	synctest.Wait()
	if s := c.Stats(); s.Pruned != pruned || s.PruneFailed != failed || s.Pending != 0 {
		t.Errorf("%+v, want %d and %d", s, pruned, failed)
	}
}

func TestPruning(t *testing.T) {
	limit := WithLimits(Limits{Requests: 1})
	run(t, []Option{WithPruning(), limit}, func(t *testing.T, c *Client, d *device) {
		d.sample(plcAddr, 7)
		d.sample(plcAddr, 7)
		d.sample(plcAddr, 8)
		h, n := d.deletes()
		if n != 7 || h.Target != plcAddr {
			t.Errorf("%d at %s", n, h.Target)
		}
		// One at a time, and the application has its place all the same.
		read := make(chan error, 1)
		go func() { _, err := c.Device(plcAddr).Read(t.Context(), 1, 2, 1); read <- err }()
		r, _ := d.next()
		if r.Command != adscodec.CmdRead {
			t.Fatalf("%+v", r)
		}
		d.send(answerTo(r), ok(1, 0, 0, 0, 5))
		if err := <-read; err != nil {
			t.Error(err)
		}
		d.send(answerTo(h), ok())
		h, n = d.deletes()
		if n != 8 {
			t.Error(n)
		}
		d.send(answerTo(h), []byte{0x05, 7, 0, 0}) // the device refuses
		c.prunedAll(t, 1, 1)
		// Each number once.
		d.sample(plcAddr, 7)
		d.sample(plcAddr, 8)
		c.prunedAll(t, 1, 1)
		// After a restart, the numbers are others.
		c.restarted(plcAddr.NetID)
		d.sample(plcAddr, 7)
		h, _ = d.deletes()
		d.send(answerTo(h), ok())
		c.prunedAll(t, 2, 1)
	})
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		d.sample(plcAddr, 7)
		c.prunedAll(t, 0, 0) // not without the option
	})
}

// A sample can come before the answer that has its number.
// Notifications that come faster than the pruning looks are all deleted.
func TestPruningTogether(t *testing.T) {
	run(t, []Option{WithPruning()}, func(t *testing.T, c *Client, d *device) {
		c.mu.Lock()
		for handle := range uint32(3) {
			c.pruneLocked(subKey{plcAddr, handle})
		}
		c.mu.Unlock()
		for want := range uint32(3) {
			h, n := d.deletes()
			if n != want {
				t.Errorf("%d, want %d", n, want)
			}
			d.send(answerTo(h), ok())
		}
		c.prunedAll(t, 3, 0)
	})
}

func TestPruningWaitsForSubscription(t *testing.T) {
	run(t, []Option{WithPruning()}, func(t *testing.T, c *Client, d *device) {
		dev, made := c.Device(plcAddr), make(chan *Subscription, 1)
		add := func() ams.Header {
			go func() {
				s, _ := dev.Subscribe(t.Context(), SubscribeRequest{Length: 1}, func(Sample) {})
				made <- s
			}()
			h, _ := d.next()
			return h
		}
		h := add()
		d.sample(plcAddr, 7)
		other := ams.Addr{NetID: plcAddr.NetID, Port: 852}
		d.sample(other, 7) // of another device
		o, _ := d.deletes()
		if o.Target != other {
			t.Error(o.Target)
		}
		d.send(answerTo(o), ok())
		d.send(answerTo(h), ok(7, 0, 0, 0))
		s := <-made
		d.sample(plcAddr, 7)
		c.prunedAll(t, 1, 0)
		// Nor while it is being removed.
		removed := make(chan error, 1)
		go func() { removed <- s.Unsubscribe(t.Context()) }()
		h, _ = d.deletes()
		d.sample(plcAddr, 7)
		d.send(answerTo(h), ok())
		if err := <-removed; err != nil {
			t.Error(err)
		}
		c.prunedAll(t, 1, 0)
		// One without an answer can still be there: nothing is deleted from now on.
		add()
		time.Sleep(time.Minute)
		<-made
		d.sample(plcAddr, 9)
		c.prunedAll(t, 1, 0)
		c.restarted(plcAddr.NetID)
		d.sample(plcAddr, 9)
		h, _ = d.deletes()
		d.send(answerTo(h), ok())
		c.prunedAll(t, 2, 0)
	})
}

// A subscription is made between the sample and the request to delete it: the request is
// not sent, and a later sample brings it back.
func TestPruningTooLate(t *testing.T) {
	run(t, []Option{WithPruning()}, func(t *testing.T, c *Client, d *device) {
		dev := c.Device(plcAddr)
		_, g := dev.hold(t.Context())
		c.mu.Lock()
		c.pruneLocked(subKey{plcAddr, 7})
		c.pruneLocked(subKey{plcAddr, 8})
		c.pruning.unsure[plcAddr]++ // as holdPruning
		c.mu.Unlock()
		c.prunedAll(t, 0, 0)
		c.mu.Lock()
		if c.pruning.tried[subKey{plcAddr, 7}] {
			t.Error("it does not come back")
		}
		delete(c.pruning.unsure, plcAddr)
		c.mu.Unlock()
		done := c.holdPruning(g, plcAddr)
		c.restarted(plcAddr.NetID)
		done(true) // of the generation before
		if len(c.pruning.unsure) != 0 {
			t.Error(c.pruning.unsure)
		}
		d.sample(plcAddr, 7)
		h, _ := d.deletes()
		d.send(answerTo(h), ok())
		c.prunedAll(t, 1, 0)
	})
}

func TestPruningLimit(t *testing.T) {
	run(t, []Option{WithPruning()}, func(t *testing.T, c *Client, d *device) {
		c.mu.Lock()
		for n := range uint32(maxPruned) {
			c.pruning.tried[subKey{plcAddr, 1000 + n}] = true
		}
		c.mu.Unlock()
		d.sample(plcAddr, 7)
		c.prunedAll(t, 0, 0)
	})
	// The connection ends with some to do.
	run(t, []Option{WithPruning()}, func(t *testing.T, c *Client, d *device) {
		d.sample(plcAddr, 7)
		d.sample(plcAddr, 8)
		d.deletes()
		_ = c.Close()
		<-c.Done()
		if s := c.Stats(); s.Pruned != 0 || s.PruneFailed != 1 || !errors.Is(c.Err(), ErrClosed) {
			t.Errorf("%+v", s)
		}
	})
}
