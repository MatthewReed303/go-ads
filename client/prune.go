// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// maxPruned is how many notifications a connection remembers for [WithPruning].
const maxPruned = 1024

// pruning is what a client with [WithPruning] knows. The mutex of the client guards it.
type pruning struct {
	tried map[subKey]bool
	todo  []pruneItem
	wake  chan struct{} // capacity 1
	out   int           // requests that are pending: 1 at most
	// unsure counts the requests about notifications that may give a device a number, or
	// take one away, at this moment. One without a known outcome stays in it.
	unsure map[ams.Addr]int
}

type pruneItem struct {
	key subKey
	of  generation
}

// pruneRequest is the key of a context for the request that deletes a notification: the
// value is its subKey.
type pruneRequest struct{}

// errPruneLater ends such a request that is not sent.
var errPruneLater = errors.New("a subscription is being made")

func newPruning() *pruning {
	return &pruning{tried: map[subKey]bool{}, wake: make(chan struct{}, 1), unsure: map[ams.Addr]int{}}
}

// pruneLocked notes a notification that nobody here has.
func (c *Client) pruneLocked(key subKey) {
	p := c.pruning
	if p.tried[key] || len(p.tried) >= maxPruned || p.unsure[key.source] > 0 {
		return
	}
	p.tried[key] = true
	p.todo = append(p.todo, pruneItem{key, generation{c, key.source.NetID, c.generations[key.source.NetID]}})
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// holdPruning keeps the pruning away from a device until done(true). It is for requests of
// one generation: a restart ends it too.
func (c *Client) holdPruning(g generation, addr ams.Addr) (done func(known bool)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pruning == nil {
		return func(bool) {}
	}
	c.pruning.unsure[addr]++
	return func(known bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if !known || g.overLocked() != nil {
			return
		}
		if c.pruning.unsure[addr]--; c.pruning.unsure[addr] == 0 {
			delete(c.pruning.unsure, addr)
		}
	}
}

// pruneAllowed is asked by the goroutine that sends, just before it does: what it sends
// later about notifications arrives later. When it is not allowed, a later sample can
// bring the notification back.
func (c *Client) pruneAllowed(r *call) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pruning.unsure[r.target] == 0 && c.subs[*r.prune] == nil
}

// forgetPrunedLocked is for a device that restarted.
func (c *Client) forgetPrunedLocked(id ams.NetID) {
	if c.pruning == nil {
		return
	}
	for key := range c.pruning.tried {
		if key.source.NetID == id {
			delete(c.pruning.tried, key)
		}
	}
	for addr := range c.pruning.unsure {
		if addr.NetID == id {
			delete(c.pruning.unsure, addr)
		}
	}
}

// prune deletes one notification after the other until the connection ends.
func (c *Client) prune() {
	defer c.wg.Done()
	defer c.goroutineEnded()
	p := c.pruning
	for {
		select {
		case <-p.wake:
		case <-c.dead:
			return
		}
		for {
			item, ok := c.nextPruned()
			if !ok {
				break
			}
			ctx := context.WithValue(item.of.in(context.Background()), pruneRequest{}, item.key)
			d := Device{c, item.key.source}
			err := d.empty(ctx, "delete an unknown notification", adscodec.CmdDeleteNotification, raw(adscodec.AppendHandle(nil, item.key.handle)))
			c.pruned(item, errors.Is(err, errPruneLater))
			switch {
			case err == nil:
				c.stats.pruned.Add(1)
			case !errors.Is(err, errPruneLater):
				c.stats.pruneFailed.Add(1)
			}
		}
	}
}

// nextPruned takes the next notification to delete, while the connection lasts.
func (c *Client) nextPruned() (item pruneItem, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.pruning
	if len(p.todo) == 0 || c.err != nil {
		return item, false
	}
	item, p.todo = p.todo[0], p.todo[1:]
	return item, true
}

// pruned notes that the request for item has ended. One that was put off can be tried again.
func (c *Client) pruned(item pruneItem, later bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruning.out = 0
	if later {
		delete(c.pruning.tried, item.key)
	}
}
