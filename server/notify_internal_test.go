// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"testing"
	"time"

	"github.com/otfabric/go-ads/ams"
)

func testConn(s *Server, ctx context.Context, out chan outFrame, subs map[uint32]*subscription) *conn {
	c := newConn(&link{h: s.host, frame: s.cfg.limits.FrameData, ctx: ctx, out: out}, s, ams.Addr{})
	c.subs = subs
	return c
}

// When the connection ends while a batch is queued, write can have emptied the
// queue before: the batch gives back its memory all the same.
func TestFlushAfterEnd(t *testing.T) {
	s, err := New(ams.Addr{Port: 851})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSymbol(Symbol{Name: "x", Type: "INT"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	sub := &subscription{handle: 1, reg: region{offset: 0, size: 2}, cyclic: true, delay: time.Second}
	c := testConn(s, ctx, make(chan outFrame, 1), map[uint32]*subscription{1: sub})
	before := s.memory.Load()
	c.sample(sub, time.Now())
	if held := s.memory.Load() - before; held != heldOverhead+2 {
		t.Errorf("a sample takes %d bytes", held)
	}
	c.flush()
	if s.memory.Load() != before || len(c.out) != 0 || c.batch != nil {
		t.Errorf("%d bytes left, %d frames, batch %v", s.memory.Load()-before, len(c.out), c.batch)
	}
}

// What a client chooses, the delay and any number of addresses, does not decide how
// much memory its samples take: neither while it has subscriptions nor after.
func TestBatchMemory(t *testing.T) {
	s, err := New(ams.Addr{Port: 851})
	if err != nil {
		t.Fatal(err)
	}
	const size = 4000
	if err := s.AddSymbol(Symbol{Name: "x", Type: "BLOB", Size: size}); err != nil {
		t.Fatal(err)
	}
	c := testConn(s, t.Context(), make(chan outFrame, 1000), map[uint32]*subscription{})
	before := s.memory.Load()
	const count = 300
	var clients []*conn
	for i := range uint16(count) { // all on one connection
		sub := &subscription{handle: 1, reg: region{offset: 0, size: size}, cyclic: true, delay: time.Hour}
		k := newConn(c.link, s, ams.Addr{Port: i})
		k.subs[1] = sub
		clients = append(clients, k)
		k.sample(sub, time.Now())
		if held := c.held.Load(); held > batchMemory {
			t.Fatalf("%d bytes after %d samples", held, i+1)
		}
	}
	waiting := 0
	for _, k := range clients {
		if k.batch != nil {
			waiting++
		}
	}
	sent := len(c.out)
	if sent == 0 || waiting == 0 || sent+waiting != count {
		t.Errorf("%d frames and %d batches", sent, waiting)
	}
	for len(c.out) > 0 {
		s.memory.Add(-(<-c.out).reserved)
	}
	for _, k := range clients {
		k.unsubscribe(1)
		if k.batch != nil {
			t.Error("a batch is left")
		}
	}
	if c.held.Load() != 0 || s.memory.Load() != before {
		t.Errorf("%d bytes, %d more in all", c.held.Load(), s.memory.Load()-before)
	}
}

// The end of one subscription leaves the samples of the others in the batch.
func TestUnsubscribeInBatch(t *testing.T) {
	s, err := New(ams.Addr{Port: 851})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSymbol(Symbol{Name: "x", Type: "INT"}); err != nil {
		t.Fatal(err)
	}
	one := &subscription{handle: 1, reg: region{offset: 0, size: 2}, cyclic: true, delay: time.Hour}
	two := &subscription{handle: 2, reg: region{offset: 0, size: 2}, cyclic: true, delay: time.Hour}
	c := testConn(s, t.Context(), make(chan outFrame, 1), map[uint32]*subscription{1: one, 2: two})
	for range 3 {
		c.sample(one, time.Now())
		c.sample(two, time.Now())
	}
	c.unsubscribe(1)
	b := c.batch
	if b == nil || len(b.samples) != 3 || b.size != 3*b.samples[0].size() || b.samples[0].sub != two || c.held.Load() != 3*(heldOverhead+2) {
		t.Errorf("%+v, %d bytes", b, c.held.Load())
	}
}

// When others have the memory, a sample first sends what waits, and is put off
// when that is not enough.
func TestSampleWithoutMemory(t *testing.T) {
	s, err := New(ams.Addr{Port: 851}, WithLimits(Limits{Memory: 4096}))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSymbol(Symbol{Name: "x", Type: "INT"}); err != nil {
		t.Fatal(err)
	}
	sub := &subscription{handle: 1, reg: region{offset: 0, size: 2}, cyclic: true, delay: time.Hour}
	c := testConn(s, t.Context(), make(chan outFrame, 2), map[uint32]*subscription{1: sub})
	c.sample(sub, time.Now())
	others := 4096 - s.memory.Load()
	if !s.reserve(others) {
		t.Fatal("no memory for others")
	}
	c.sample(sub, time.Now()) // the frame of the first takes less than the sample did, and not little enough
	if len(c.out) != 1 || s.stats.delayed.Load() != 1 || c.batch != nil || c.held.Load() != 0 {
		t.Errorf("%d frames, %d samples put off, batch %v, %d bytes", len(c.out), s.stats.delayed.Load(), c.batch, c.held.Load())
	}
}

// A look at a large value that did not change leaves the batches alone.
func TestLargeUnchanged(t *testing.T) {
	s, err := New(ams.Addr{Port: 851})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSymbol(Symbol{Name: "x", Type: "BLOB", Size: batchMemory}); err != nil {
		t.Fatal(err)
	}
	small := &subscription{handle: 1, reg: region{offset: 0, size: 2}, cyclic: true, delay: time.Hour}
	large := &subscription{handle: 2, reg: region{offset: 0, size: batchMemory}, delay: time.Hour, last: make([]byte, batchMemory)}
	c := testConn(s, t.Context(), make(chan outFrame, 2), map[uint32]*subscription{1: small, 2: large})
	c.sample(small, time.Now())
	c.sample(large, time.Now())
	if len(c.out) != 0 || c.batch == nil || c.held.Load() != heldOverhead+2 {
		t.Errorf("%d frames, batch %v, %d bytes", len(c.out), c.batch, c.held.Load())
	}
}

// A sample that fills a batch does not wait, and neither do those before it.
func TestLargeSample(t *testing.T) {
	s, err := New(ams.Addr{Port: 851})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSymbol(Symbol{Name: "x", Type: "BLOB", Size: 2 * batchSize}); err != nil {
		t.Fatal(err)
	}
	small := &subscription{handle: 1, reg: region{offset: 0, size: 2}, cyclic: true, delay: time.Hour}
	large := &subscription{handle: 2, reg: region{offset: 0, size: 2 * batchSize}, cyclic: true, delay: time.Hour}
	c := testConn(s, t.Context(), make(chan outFrame, 2), map[uint32]*subscription{1: small, 2: large})
	c.sample(small, time.Now())
	c.sample(large, time.Now())
	if len(c.out) != 2 || c.batch != nil || c.held.Load() != 0 {
		t.Fatalf("%d frames, batch %v, %d bytes", len(c.out), c.batch, c.held.Load())
	}
	if first, second := <-c.out, <-c.out; len(first.b) > 200 || len(second.b) < 2*batchSize {
		t.Errorf("frames of %d and %d bytes", len(first.b), len(second.b))
	}
}
