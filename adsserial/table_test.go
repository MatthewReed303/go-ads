// SPDX-License-Identifier: MIT

package adsserial

import (
	"bytes"
	"os"
	"testing"
	"testing/synctest"
	"time"
)

// settled is the wait of carried for a bubble: nothing takes real time there.
func settled(t *testing.T) func(string, func() bool) {
	return func(what string, ok func() bool) {
		t.Helper()
		synctest.Wait()
		for range 1000 {
			if ok() {
				return
			}
			time.Sleep(time.Millisecond)
			synctest.Wait()
		}
		t.Errorf("waited in vain for %s", what)
	}
}

// A client and a device do over a serial line what they do over TCP: the table is that of
// package server.
func TestBehaviour(t *testing.T) {
	for name, cfg := range map[string][2]Config{
		"point to point":   {{}, {}},
		"with addresses":   {{Address: 1, Peer: 2}, {Address: 2, Peer: 1}},
		"with repetitions": {{Repeats: 2, Idle: 10 * time.Second}, {Repeats: 2, Idle: 10 * time.Second}},
	} {
		t.Run(name, func(t *testing.T) {
			run(t, cfg[0], func(t *testing.T, b *bench) {
				c, _ := b.dial(t, cfg[1])
				behaviour(t, carried{client: c, device: b.s, longest: MaxData - 12, wait: settled(t)})
				if b.writes != 0 || b.opened != [2]int{1, 1} {
					t.Errorf("%d writes to another group, and the ports were opened %v times", b.writes, b.opened)
				}
			})
		})
	}
}

func TestBehaviourIsACopy(t *testing.T) {
	same(t, "behaviour_test.go", "../server/behaviour_test.go")
}

// same compares a file with the one it is a copy of, behind the name of the package.
func same(t *testing.T, copied, original string) {
	t.Helper()
	body := func(name string) []byte {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		_, after, ok := bytes.Cut(b, []byte("\nimport ("))
		if !ok {
			t.Fatal(name, "has no imports")
		}
		return after
	}
	if !bytes.Equal(body(copied), body(original)) {
		t.Errorf("%s differs from %s", copied, original)
	}
}
