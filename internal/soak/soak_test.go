// SPDX-License-Identifier: MIT

package soak

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func heaps(values ...uint64) (list []Sample) {
	for _, v := range values {
		list = append(list, Sample{Heap: v})
	}
	return list
}

func TestJudge(t *testing.T) {
	const m = 1 << 20
	// What each round of a night leaves behind, and is less than a page.
	var slow []uint64
	for i := range uint64(1500) {
		slow = append(slow, 4*m+i*1024)
	}
	for name, c := range map[string]struct {
		heaps []uint64
		want  string
	}{
		"the same":         {[]uint64{m, m, m, m, m, m}, ""},
		"less":             {[]uint64{4 * m, 4 * m, m, m, m, m}, ""},
		"one round higher": {[]uint64{m, m, m, m, m, m, m, 9 * m, m}, ""},
		"grows":            {[]uint64{m, m, 2 * m, 2 * m, 3 * m, 3 * m}, "grew from 1048576 to 3145728 bytes in 6 rounds, about 524288 for each"},
		"grows slowly":     {slow, "about 1024 for each"},
		"too few":          {[]uint64{m, m}, "2 rounds are too few"},
	} {
		if err := judge(heaps(c.heaps...)); (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// What is open after a round is seen, and that it ended.
func TestSettle(t *testing.T) {
	before := settle(Sample{})
	if before.Goroutines == 0 || before.Heap == 0 || before.Files == 0 {
		t.Fatalf("%+v", before)
	}
	end, ended := make(chan struct{}), make(chan struct{})
	go func() { defer close(ended); <-end }()
	if now := settle(Sample{}); now.Goroutines != before.Goroutines+1 {
		t.Errorf("%d goroutines, before one more %d", now.Goroutines, before.Goroutines)
	}
	if runtime.GOOS != "windows" {
		f, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		if got := files(); got != before.Files+1 {
			t.Errorf("%d files, before one more %d", got, before.Files)
		}
		_ = f.Close()
	}
	close(end)
	<-ended
	if now := settle(before); now.Goroutines > before.Goroutines || now.Files > before.Files {
		t.Errorf("%+v, before %+v", now, before)
	}
}

func TestRunAndReport(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(reportEnv, dir)
	t.Setenv(durationEnv, "1ms")
	t.Setenv(seedEnv, "40")
	var seeds []uint64
	Run(t, func(_ *testing.T, seed uint64) uint64 { seeds = append(seeds, seed); return 5 })
	if len(seeds) < fewRounds || seeds[0] != 40 || seeds[1] != 41 {
		t.Errorf("%v", seeds)
	}
	b, err := os.ReadFile(filepath.Join(dir, "TestRunAndReport.csv"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 1+len(seeds) || lines[0] != "round,seconds,operations,heap_bytes,stack_bytes,goroutines,files" || !strings.HasPrefix(lines[2], "2,") || strings.Split(lines[2], ",")[2] != "10" {
		t.Errorf("%q", lines)
	}
}
