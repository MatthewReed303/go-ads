// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"fmt"

	"github.com/otfabric/go-ads/ams"
)

// generation is the time between two restarts of a device, for one client. All ports
// of a NetID have the same. What a device gave out, such as a handle, belongs to one, and
// so does every request about it: see [Client.register].
type generation struct {
	c  *Client
	id ams.NetID
	n  uint64
}

type generationKey struct{}

// in returns a context for requests that make sense in this generation only.
func (g generation) in(ctx context.Context) context.Context {
	return context.WithValue(ctx, generationKey{}, g)
}

// over returns [ErrRestarted] when the generation has ended.
func (g generation) over() error {
	g.c.mu.Lock()
	defer g.c.mu.Unlock()
	return g.overLocked()
}

func (g generation) overLocked() error {
	if g.c.generations[g.id] == g.n {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrNotSent, ErrRestarted)
}

// hold begins an operation of several requests that belong together: ctx is for the
// generation of now, unless it is for one already.
func (d *Device) hold(ctx context.Context) (context.Context, generation) {
	if g, ok := generationOf(ctx, d.c, d.addr.NetID); ok {
		return ctx, g
	}
	g := d.c.generation(d.addr.NetID)
	return g.in(ctx), g
}

// generation returns the generation of a device as it is now.
func (c *Client) generation(id ams.NetID) generation {
	c.mu.Lock()
	defer c.mu.Unlock()
	return generation{c, id, c.generations[id]}
}

func generationOf(ctx context.Context, c *Client, id ams.NetID) (generation, bool) {
	g, ok := ctx.Value(generationKey{}).(generation)
	return g, ok && g.c == c && g.id == id
}

// restarted begins the next generation of a device. Requests on their way end with
// [ErrOutcomeUnknown], and an answer that comes later is dropped, since its number is not
// waited for. Subscriptions end without a word to the device, which has them no more.
func (c *Client) restarted(id ams.NetID) {
	calls, subs, dropped := c.next(id)
	c.unmatchedSamples(dropped)
	for _, r := range calls {
		r.result <- result{err: r.failed(ErrRestarted)}
	}
	for _, s := range subs {
		s.end(ErrRestarted)
	}
}

// next begins the next generation of a device, and takes what belongs to the one before.
func (c *Client) next(id ams.NetID) (calls []*call, subs []*Subscription, dropped int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generations == nil {
		c.generations = map[ams.NetID]uint64{}
	}
	c.generations[id]++
	for _, r := range c.pending {
		if r.target.NetID == id {
			delete(c.pending, r.id)
			c.free(r)
			calls = append(calls, r)
		}
	}
	for key, s := range c.subs {
		if key.source.NetID == id {
			delete(c.subs, key)
			subs = append(subs, s)
		}
	}
	c.forgetPrunedLocked(id)
	dropped = c.dropEarlyLocked(func(a ams.Addr) bool { return a.NetID == id })
	c.programs.Range(func(addr, p any) bool {
		if addr.(ams.Addr).NetID == id {
			p := p.(*programState)
			p.changed(p.now())
		}
		return true
	})
	return calls, subs, dropped
}
