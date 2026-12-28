// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/server"
)

// The functions for several variables release what they opened, and CloseMany leaves a nil
// entry out, wherever in the list an entry without a variable is.
func TestManyReleaseAroundMissingEntries(t *testing.T) {
	run(t, nil, func(t *testing.T, b *bench) {
		plant(t, b)
		for i := range 600 {
			if err := b.AddSymbol(server.Symbol{Name: fmt.Sprintf("Q.n%d", i), Type: "ST_Motor", Writable: true}); err != nil {
				t.Fatal(err)
			}
		}
		c, err := client.Dial(t.Context(), "plc", client.WithDialer(b.ln.Dialer("192.0.2.20:5000")))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close(); <-c.Done() })
		d, ctx := c.Device(plc), context.WithoutCancel(t.Context())
		types, err := d.Types(ctx)
		if err != nil {
			t.Fatal(err)
		}
		names := func(n int, missing ...int) []string {
			list := make([]string, n)
			for i := range list {
				list[i] = fmt.Sprintf("Q.n%d.speed", i)
			}
			for _, i := range missing {
				list[i] = "Q.none.speed"
			}
			return list
		}
		for what, list := range map[string][]string{
			"all are there":                 names(600),
			"the first is missing":          names(600, 0),
			"the last of a command":         names(600, 499),
			"the first of the next command": names(600, 500),
			"the one after a full command":  names(501, 500),
			"several":                       names(600, 0, 1, 499, 500, 501, 599),
		} {
			if _, err := client.ReadMany[float32](ctx, types, list); c.Stats().Handles != 0 {
				t.Errorf("%s: %d handles are open after ReadMany: %.80v", what, c.Stats().Handles, err)
			}
		}
		vars, err := client.OpenMany[float32](ctx, types, names(500))
		if err != nil {
			t.Fatal(err)
		}
		list := append([]*client.Variable[float32]{nil, nil}, vars...)
		if err := client.CloseMany(ctx, append(list, nil)); err != nil || c.Stats().Handles != 0 {
			t.Errorf("CloseMany with entries that are nil: %d handles are open: %.80v", c.Stats().Handles, err)
		}
		if err := client.CloseMany(ctx, []*client.Variable[float32]{nil, nil}); err != nil {
			t.Error(err)
		}
	})
}
