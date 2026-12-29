//go:build soak

// A copy of internal/soak/soak.go of the core module, which this one can import only from a
// release on. Change it there; `make soak` compares them.

// SPDX-License-Identifier: MIT

// Package soak repeats a round of work and shows that nothing of a round stays: no
// goroutine, no open file and no memory. A round ends idle, with only that open which was
// open before the first one, so what is left is a leak and no load.
package soak

import (
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"testing"
	"time"
)

const (
	durationEnv = "ADS_SOAK_DURATION" // how long each test repeats its rounds; without it, a few rounds
	reportEnv   = "ADS_SOAK_REPORT"   // a directory that gets the samples of each test as <test>.csv
	seedEnv     = "ADS_SOAK_SEED"     // the seed of the first round, to repeat a run

	fewRounds = 3

	// What the heap may grow between the first and the last third of a run. The live heap
	// of an idle round varies by some tens of KiB, and grows by 480 bytes with each new
	// record of the most goroutines at a time: Go keeps their descriptors for the next
	// ones. A KiB that each round of a nightly run leaves behind is more than this.
	growth = 512 << 10
	// The samples are kept until the report. Their room is made before the first round, so
	// that it is no growth, and a run that would take more ends.
	mostRounds = 20_000
)

// Sample is what the process had in use after a round, when it was idle.
type Sample struct {
	Round      int
	Elapsed    time.Duration
	Operations uint64 // since the start
	Heap       uint64 // bytes of live objects, after a collection
	Stacks     uint64 // bytes
	Goroutines int
	Files      int // open file descriptors, or -1 where they cannot be counted
}

// Run repeats round, with a seed of its own each time, for [durationEnv] or [fewRounds]
// times. round returns how many operations it did. It fails t when a round leaves a
// goroutine or a file open, and at the end when the live heap has grown.
func Run(t *testing.T, round func(t *testing.T, seed uint64) (operations uint64)) {
	t.Helper()
	var duration time.Duration
	if v := os.Getenv(durationEnv); v != "" {
		var err error
		if duration, err = time.ParseDuration(v); err != nil || duration <= 0 {
			t.Fatalf("%s=%q is no duration: %v", durationEnv, v, err)
		}
	}
	seed := uint64(1)
	if v := os.Getenv(seedEnv); v != "" {
		var err error
		if seed, err = strconv.ParseUint(v, 10, 64); err != nil {
			t.Fatalf("%s=%q: %v", seedEnv, v, err)
		}
	} else if duration > 0 {
		seed = uint64(time.Now().UnixNano())
	}
	samples := make([]Sample, 0, mostRounds)
	defer func() { report(t, samples) }()
	start, operations := time.Now(), uint64(0)
	var idle Sample // after the first round, which also makes what stays on purpose
	for n := 1; n <= mostRounds && (n <= fewRounds || time.Since(start) < duration); n++ {
		operations += round(t, seed+uint64(n-1))
		if t.Failed() {
			t.Fatalf("round %d failed: %s=%d repeats it as the first one", n, seedEnv, seed+uint64(n-1))
		}
		s := settle(idle)
		s.Round, s.Elapsed, s.Operations = n, time.Since(start), operations
		samples = append(samples, s)
		if n == 1 {
			idle = s
		}
		if s.Goroutines > idle.Goroutines || s.Files > idle.Files {
			t.Fatalf("round %d (%s=%d) left something open: %d goroutines and %d files, after the first round %d and %d\n%s",
				n, seedEnv, seed+uint64(n-1), s.Goroutines, s.Files, idle.Goroutines, idle.Files, stacks())
		}
	}
	if err := judge(samples); err != nil {
		t.Error(err)
	}
	last := samples[len(samples)-1]
	t.Logf("%d rounds and %d operations in %v from seed %d: heap %d KiB after the first round and %d KiB at the end, %d goroutines, %d files",
		last.Round, last.Operations, last.Elapsed.Round(time.Second), seed, samples[0].Heap>>10, last.Heap>>10, last.Goroutines, last.Files)
}

// settle returns what is in use when the process is idle. What a round closed may still be
// ending, so it waits until no more is open than in want; it gives up after a time that no
// machine needs, and the caller sees what was left. Without a want it waits until nothing
// changes any more.
func settle(want Sample) Sample {
	var s Sample
	for last, end := (Sample{}), time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		s.Goroutines, s.Files = runtime.NumGoroutine(), files()
		if want.Goroutines > 0 && s.Goroutines <= want.Goroutines && s.Files <= want.Files || want.Goroutines == 0 && s == last {
			break
		}
		last = s
	}
	// Twice: what a sync.Pool holds survives one collection.
	runtime.GC()
	debug.FreeOSMemory()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	s.Heap, s.Stacks = m.HeapAlloc, m.StackInuse
	return s
}

// judge compares the middle values of the first and the last third of the samples. One
// round that kept more or less for a moment does not decide.
func judge(samples []Sample) error {
	third := len(samples) / 3
	if third == 0 {
		return fmt.Errorf("%d rounds are too few to compare", len(samples))
	}
	first, last := middle(samples[:third]), middle(samples[len(samples)-third:])
	if last > first+growth {
		return fmt.Errorf("the live heap grew from %d to %d bytes in %d rounds, about %d for each", first, last, len(samples), (last-first)/uint64(len(samples)-third))
	}
	return nil
}

func middle(samples []Sample) uint64 {
	heaps := make([]uint64, len(samples))
	for i, s := range samples {
		heaps[i] = s.Heap
	}
	slices.Sort(heaps)
	return heaps[len(heaps)/2]
}

// files counts the open file descriptors, sockets included.
func files() int {
	for _, dir := range []string{"/proc/self/fd", "/dev/fd"} {
		if list, err := os.ReadDir(dir); err == nil {
			return len(list)
		}
	}
	return -1
}

func stacks() []byte {
	b := make([]byte, 1<<20)
	return b[:runtime.Stack(b, true)]
}

// report writes the samples also of a run that failed.
func report(t *testing.T, samples []Sample) {
	dir := os.Getenv(reportEnv)
	if dir == "" {
		return
	}
	f, err := os.Create(filepath.Join(dir, filepath.Base(t.Name())+".csv"))
	if err != nil {
		t.Error(err)
		return
	}
	w := csv.NewWriter(f)
	rows := [][]string{{"round", "seconds", "operations", "heap_bytes", "stack_bytes", "goroutines", "files"}}
	for _, s := range samples {
		rows = append(rows, []string{strconv.Itoa(s.Round), strconv.FormatFloat(s.Elapsed.Seconds(), 'f', 1, 64), strconv.FormatUint(s.Operations, 10),
			strconv.FormatUint(s.Heap, 10), strconv.FormatUint(s.Stacks, 10), strconv.Itoa(s.Goroutines), strconv.Itoa(s.Files)})
	}
	if err := w.WriteAll(rows); err != nil {
		t.Error(err)
	}
	if err := f.Close(); err != nil {
		t.Error(err)
	}
}
