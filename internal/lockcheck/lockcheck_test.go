// SPDX-License-Identifier: MIT

package lockcheck

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// byDefer are the packages where every Lock has its deferred Unlock behind it: those
// that call functions of the application and recover what these do. Such a function
// can call the package again, and a panic under a mutex there would come out with the
// mutex held, in a process that goes on.
var byDefer = []string{
	"adsserial",
	"discovery",
	"internal/events",
	"internal/handshake",
	"internal/transaction",
	"internal/transaction/model",
	"internal/transaction/reference",
	"server",
	"adsmqtt",
	"client",
	"twin",
}

// withoutRecover are the packages that release a mutex without defer somewhere, and
// why that leaves no mutex held: nothing in them recovers a panic, so a panic under a
// mutex ends the process, and the mutex with it.
var withoutRecover = map[string]string{
	"adsmqtt/internal/testbroker": "a broker for tests, without recover",
	"capture":                     "the recorder calls nothing of the application under its mutex, and has no recover",
	"examples/internal/extest":    "a helper of the examples, without recover",
	"internal/simplc":             "a PLC for tests, without recover",
}

// fewer are the packages that recover and have locks without defer, with how many: the
// number goes down only, until the package is in byDefer.
var fewer = map[string]int{}

// underMutex are the calls of others with a mutex held that stay in the packages which call
// what the application gave, and why each does no harm. Anything else is called after the
// mutex is released: a Close can wait for a function of the application that needs it.
var underMutex = map[string]map[string]string{
	"server": {
		"openFile: o.file.Close":  "a file of the operating system",
		"linkLocked: l.t.MaxData": "of our own transport, which has the number",
	},
	"internal/handshake":             {},
	"internal/events":                {},
	"internal/transaction":           {},
	"internal/transaction/model":     {},
	"internal/transaction/reference": {},
	"adsmqtt":                        {},
	"adsserial": {
		"put: c.port.Write": "the mutex is for that alone: one frame after the other",
		"Accept: l.open":    "one Accept after the other, whose context the Close of the listener ends first",
	},
}

// Nothing of somebody else is called with a mutex held, but what the list says.
func TestCallsUnderMutex(t *testing.T) {
	for dir, allowed := range underMutex {
		r, err := Read(filepath.Join("..", "..", filepath.FromSlash(dir)))
		if err != nil || r.Locks == 0 {
			t.Fatalf("%s: %d locks, %v", dir, r.Locks, err)
		}
		for _, call := range r.Under {
			if allowed[call] == "" {
				t.Errorf("%s: %s, with a mutex held", dir, call)
			}
		}
		for call := range allowed {
			if !slices.Contains(r.Under, call) {
				t.Errorf("%s: %s is in the list, and not in the source", dir, call)
			}
		}
	}
}

// Every package of the tree that locks a mutex keeps one of the rules above, and the
// lists say nothing that the source does not.
func TestLocksOfAllPackages(t *testing.T) {
	root := filepath.Join("..", "..")
	strict := map[string]bool{}
	for _, dir := range byDefer {
		strict[dir] = true
	}
	seen := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		if name := d.Name(); path != root && (strings.HasPrefix(name, ".") || name == "testdata") {
			return filepath.SkipDir
		}
		dir := filepath.ToSlash(strings.TrimPrefix(strings.TrimPrefix(path, root), string(filepath.Separator)))
		r, err := Read(path)
		if err != nil {
			return err
		}
		if r.Locks == 0 {
			return nil
		}
		seen[dir] = true
		reason, free := withoutRecover[dir]
		most, counted := fewer[dir]
		switch {
		case strict[dir]:
			for _, where := range r.Bare {
				t.Errorf("%s: %s", dir, where)
			}
		case free:
			if r.Recovers != 0 || reason == "" || len(r.Bare) == 0 {
				t.Errorf("%s: %d calls of recover and %d locks without defer: it belongs in byDefer", dir, r.Recovers, len(r.Bare))
			}
		case counted:
			if len(r.Bare) > most || len(r.Bare) == 0 {
				t.Errorf("%s: %d locks without defer, and the list says %d:\n%s", dir, len(r.Bare), most, strings.Join(r.Bare, "\n"))
			}
		case len(r.Bare) > 0 || r.Recovers > 0:
			t.Errorf("%s: %d locks, %d without defer, %d calls of recover: it is in no list", dir, r.Locks, len(r.Bare), r.Recovers)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for dir := range strict {
		if !seen[dir] {
			t.Errorf("%s: no package with a mutex", dir)
		}
	}
	for dir := range withoutRecover {
		if !seen[dir] {
			t.Errorf("%s: no package with a mutex", dir)
		}
	}
}

// Read finds a Lock in each kind of block, tells one with its deferred Unlock from one
// without, and counts recover.
func TestRead(t *testing.T) {
	dir := t.TempDir()
	src := `package p

import "sync"

type T struct{ mu, other sync.RWMutex }

func (t *T) good() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.mu.RLock()
	defer t.mu.RUnlock()
}

func (t *T) bad(c chan int, n int) {
	t.mu.Lock()
	t.mu.Unlock()
	switch n {
	case 1:
		t.mu.RLock()
		defer t.mu.Unlock() // the other kind
	}
	select {
	case <-c:
		t.mu.Lock()
		defer t.other.Unlock() // another mutex
	}
	func() {
		defer func() { _ = recover() }()
		t.mu.Lock()
	}()
	t.mu.TryLock()
	sync.OnceFunc(func() {})()
}

func (t *T) under(c io.Closer) {
	c.Close()
	func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		c.Close()
		go func() { c.Close() }()
	}()
	c.Close()
	t.mu.RLock()
	defer t.mu.RUnlock()
	c.String()
	c.(net.Conn).RemoteAddr()
}

func (t *T) allLocked(c io.Closer) { defer c.Close() }
`
	if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "p_test.go"), []byte("package p\nfunc f(t *T) { t.mu.Lock() }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub.go"), 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := Read(dir)
	if err != nil || r.Locks != 8 || len(r.Bare) != 4 || r.Recovers != 1 {
		t.Fatalf("%+v, %v", r, err)
	}
	if want := []string{"under: c.Close", "under: c.(net.Conn).RemoteAddr", "allLocked: c.Close"}; !slices.Equal(r.Under, want) {
		t.Errorf("with a mutex held: %q, want %q", r.Under, want)
	}
	for i, line := range []string{"p.go:15:", "p.go:19:", "p.go:24:", "p.go:29:"} {
		if !strings.Contains(r.Bare[i], line) {
			t.Errorf("%s, want line %s", r.Bare[i], line)
		}
	}
	if _, err := Read(filepath.Join(dir, "none")); err == nil {
		t.Error("a directory that is not there")
	}
	if err := os.WriteFile(filepath.Join(dir, "broken.go"), []byte("package"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir); err == nil {
		t.Error("a file that is no Go")
	}
}
