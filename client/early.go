// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"errors"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

const (
	maxEarly = 1 << 20 // bytes of the samples that wait, with their overhead
	maxUsed  = 1 << 14 // numbers of notifications
)

// early has the samples that came before the answer with the number of their notification.
// Beckhoff specifies no order, and there are devices that send the first sample first.
//
// Who has a sample is known only when the answer is there. A late one of a subscription
// that ended must not become the first one of another with the same number. So nothing is
// kept for a number that this connection had before: such a sample is dropped.
type early struct {
	adding  map[ams.Addr]int // requests that wait for a number
	used    map[subKey]bool
	samples map[subKey][]adscodec.Sample
	bytes   int64
}

// expect says that a request for a notification begins. The function that it returns says
// that it has ended, and drops what nobody took when it was the last one.
func (c *Client) expect(source ams.Addr) (done func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.early.adding == nil {
		c.early = early{map[ams.Addr]int{}, map[subKey]bool{}, map[subKey][]adscodec.Sample{}, 0}
	}
	c.early.adding[source]++
	return func() { c.unmatchedSamples(c.added(source)) }
}

// added ends what expect began, and returns how many samples it dropped.
func (c *Client) added(source ams.Addr) (dropped int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.early.adding[source]--; c.early.adding[source] == 0 {
		delete(c.early.adding, source)
		dropped = c.dropEarlyLocked(func(a ams.Addr) bool { return a == source })
	}
	return dropped
}

func (c *Client) unmatchedSamples(n int) {
	for range n {
		c.count(&c.stats.unmatched, "unmatched", errors.New("sample for an unknown notification handle"))
	}
}

// keepLocked keeps a sample that has no subscription, if it can be that of one that is being
// made.
func (c *Client) keepLocked(key subKey, s adscodec.Sample) bool {
	e, cost := &c.early, int64(len(s.Data)+sampleOverhead)
	if e.adding[key.source] == 0 || e.used[key] || len(e.used) >= maxUsed || e.bytes+cost > maxEarly || !c.reserve(cost) {
		return false
	}
	e.bytes += cost
	s.Data = bytes.Clone(s.Data)
	e.samples[key] = append(e.samples[key], s)
	return true
}

// takeLocked returns the samples that came for a new subscription, and gives their memory
// back: they are counted for its queue then.
func (c *Client) takeLocked(key subKey) []adscodec.Sample {
	e := &c.early
	samples := e.samples[key]
	delete(e.samples, key)
	for _, s := range samples {
		cost := int64(len(s.Data) + sampleOverhead)
		e.bytes -= cost
		c.memory.Add(-cost)
	}
	return samples
}

func (c *Client) dropEarlyLocked(of func(ams.Addr) bool) (n int) {
	for key := range c.early.samples {
		if of(key.source) {
			n += len(c.takeLocked(key))
		}
	}
	return n
}
