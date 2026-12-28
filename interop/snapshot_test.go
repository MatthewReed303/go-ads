// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"bytes"
	"context"
	"testing"

	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/snapshot"
)

// testSnapshot saves the variables of a device that is not ours, changes some, and restores
// them from the file.
func testSnapshot(ctx context.Context, t *testing.T, d *client.Device, change map[string]any) {
	saved, err := snapshot.Take(ctx, d, snapshot.Options{Patterns: []string{"**"}, ReadTwice: true})
	if err != nil {
		t.Fatal(err)
	}
	var file bytes.Buffer
	if err := saved.Write(&file); err != nil {
		t.Fatal(err)
	}
	if saved, err = snapshot.Read(&file); err != nil {
		t.Fatal(err)
	}
	p, err := saved.Validate(ctx, d, nil)
	if err != nil {
		t.Fatal(err)
	}
	var except []string
	same := 0
	for _, v := range p.Variables {
		if v.Status == snapshot.Same {
			same++
		}
	}
	for _, v := range p.Problems() {
		t.Logf("left out: %s, %s %s", v.Name, v.Status, v.Detail)
		except = append(except, v.Name)
	}
	if same < 10 {
		t.Fatalf("%d of %d variables are the same", same, len(p.Variables))
	}
	for name, v := range change {
		if err := client.Write[any](ctx, d, name, v); err != nil {
			t.Fatal(name, err)
		}
	}
	var before *snapshot.Snapshot
	r, err := saved.Restore(ctx, d, snapshot.RestoreOptions{Except: except, WhileRunning: true, UndetectedOnlineChange: true,
		Backup: func(_ context.Context, s *snapshot.Snapshot) error { before = s; return nil }})
	if err != nil || !r.Complete() || len(r.Writes) != len(change) || len(before.Variables) != len(change) {
		t.Fatalf("%+v, %v", r, err)
	}
	if p, err = saved.Validate(ctx, d, except); err != nil {
		t.Fatal(err)
	}
	for _, v := range p.Variables {
		if v.Status != snapshot.Same && v.Status != snapshot.LeftOut {
			t.Errorf("after the restore: %s, %s %s", v.Name, v.Status, v.Detail)
		}
	}
}
