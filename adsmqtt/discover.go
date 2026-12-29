// SPDX-License-Identifier: MIT

package adsmqtt

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/otfabric/go-ads/ams"
)

// maxStations is how many stations a search returns.
const maxStations = 4096

// Discover listens for a time, and returns what the stations of the network say about
// themselves, in the order of their NetIDs. It publishes nothing. Whoever may publish on the
// network can claim to be any station, and a station that says nothing is not in the result.
func Discover(ctx context.Context, cfg Config, listen time.Duration) ([]Station, error) {
	cfg, err := cfg.prepare()
	if err != nil {
		return nil, err
	}
	s, err := join(ctx, cfg, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.leave(nil, nil) }()
	var mu sync.Mutex
	found := map[ams.NetID]Station{}
	first, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	if err := s.watch(first, func(about Station, _, _ bool) {
		mu.Lock()
		defer mu.Unlock()
		if _, ok := found[about.NetID]; ok || len(found) < maxStations {
			found[about.NetID] = about
		}
	}); err != nil {
		return nil, err
	}
	s.notes.put(note{Event: Event{Kind: Connected}})
	t := time.NewTimer(listen)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.done:
		return nil, s.err
	}
	mu.Lock()
	defer mu.Unlock()
	all := make([]Station, 0, len(found))
	for _, about := range found {
		all = append(all, about)
	}
	slices.SortFunc(all, func(a, b Station) int { return slices.Compare(a.NetID[:], b.NetID[:]) })
	return all, nil
}
