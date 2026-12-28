// SPDX-License-Identifier: MIT

package events

import (
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got []int
		gate, ended := make(chan struct{}), make(chan struct{})
		q := New(2, func(v int) {
			<-gate
			switch v {
			case 2:
				panic("observer")
			case 3:
				runtime.Goexit()
			}
			got = append(got, v)
		}, func() { close(ended) })
		q.Put(1)
		synctest.Wait() // 1 is with the function
		q.Put(2)
		q.Put(3)
		q.Put(4) // the queue is full
		if q.Dropped() != 1 {
			t.Error(q.Dropped())
		}
		close(gate)
		synctest.Wait()
		q.Put(5)
		q.Stop()
		<-ended
		q.Put(6) // nobody would deliver it
		if !slices.Equal(got, []int{1, 5}) || q.Dropped() != 4 {
			t.Errorf("%v, %d dropped", got, q.Dropped())
		}
	})
	var none *Queue[int]
	none.Put(1)
	none.Stop()
	if none.Dropped() != 0 {
		t.Error("a nil queue drops")
	}
}

func TestLimiter(t *testing.T) {
	var l Limiter[string]
	t0 := time.Unix(100, 0)
	for _, c := range []struct {
		kind       string
		after      time.Duration
		ok         bool
		suppressed uint64
	}{{"a", 0, true, 0}, {"a", 1, false, 0}, {"b", 1, true, 0}, {"a", 2, false, 0}, {"a", time.Second, true, 2}, {"a", 2 * time.Second, true, 0}} {
		if ok, n := l.Allow(c.kind, t0.Add(c.after)); ok != c.ok || n != c.suppressed {
			t.Errorf("%s after %v: %v %d", c.kind, c.after, ok, n)
		}
	}
}

// A class of a shared queue has its own room: a flood of one class loses values of
// that class only, and the order is that in which the values came.
func TestShared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got []int
		gate, ended := make(chan struct{}), make(chan struct{})
		s := NewShared([]int{2, 1}, func(v int) {
			<-gate
			if v == 100 {
				panic("observer")
			}
			got = append(got, v)
		}, func() { close(ended) })
		s.Put(0, 1)
		synctest.Wait() // with the function: its room is free again
		for v := 2; v < 10; v++ {
			s.Put(0, v)
		}
		s.Put(1, 100)
		s.Put(1, 101)
		if s.Dropped(0) != 6 || s.Dropped(1) != 1 || s.Panics() != 0 {
			t.Error(s.Dropped(0), s.Dropped(1))
		}
		close(gate)
		synctest.Wait()
		s.Put(1, 102)
		s.Put(0, 4)
		s.Stop()
		<-ended
		s.Put(0, 5) // nobody would deliver it
		if want := []int{1, 2, 3, 102, 4}; !slices.Equal(got, want) || s.Dropped(0) != 7 || s.Dropped(1) != 1 || s.Panics() != 1 {
			t.Error(got, s.Dropped(0), s.Dropped(1), s.Panics())
		}
	})
	var none *Shared[int]
	none.Put(0, 1)
	none.Stop()
	var q *Queue[int]
	if none.Dropped(0) != 0 || none.Panics() != 0 || q.Panics() != 0 {
		t.Error("a queue that is not there")
	}
}

func TestWindow(t *testing.T) {
	w := Window{Most: 2}
	now := time.Unix(1000, 0)
	var passed, suppressed []uint64
	for i := range 10 {
		ok, n := w.Allow(now.Add(time.Duration(i) * 250 * time.Millisecond))
		if ok {
			passed, suppressed = append(passed, uint64(i)), append(suppressed, n)
		}
	}
	if !slices.Equal(passed, []uint64{0, 1, 4, 5, 8, 9}) || !slices.Equal(suppressed, []uint64{0, 0, 2, 0, 2, 0}) {
		t.Error(passed, suppressed)
	}
	if ok, _ := w.Allow(now.Add(-time.Hour)); !ok { // the clock went back
		t.Error("a window that never ends")
	}
}
