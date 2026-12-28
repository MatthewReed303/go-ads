// SPDX-License-Identifier: MIT

package server

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

type fakeStore struct {
	*served
	c *conn
	t *testing.T
}

func newFakeStore(t *testing.T) fakeStore {
	t.Helper()
	f, err := OpenFiles(t.TempDir(), FileOptions{Write: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	s, err := New(ams.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ServeFiles(f); err != nil {
		t.Fatal(err)
	}
	return fakeStore{s.servedFiles(), newConn(&link{h: s.host, frame: s.cfg.limits.FrameData, ctx: t.Context()}, s, ams.Addr{}), t}
}

func (f fakeStore) try(mode adscodec.FileMode) (uint32, error) {
	b, err := f.c.openFile(f.served, (mode | adscodec.FileModeBinary).WithRoot(1), Request{ReadLength: 4, Data: []byte("a")})
	if err != nil {
		return 0, err
	}
	return adscodec.ParseHandle(b)
}

func (f fakeStore) take() (uint32, *openFile) {
	f.t.Helper()
	h, err := f.try(adscodec.FileModeWrite | adscodec.FileModePlus)
	if err != nil {
		f.t.Fatal(err)
	}
	return h, getHandle(f.served, f.c, filesOf, h)
}

func (f fakeStore) requests() map[string]func(Request) ([]byte, error) {
	var held int64
	return map[string]func(Request) ([]byte, error){
		"close": func(r Request) ([]byte, error) { return f.c.closeFile(f.served, r) },
		"read":  func(r Request) ([]byte, error) { return f.c.readFile(f.served, r, &held) },
		"write": func(r Request) ([]byte, error) { return f.c.writeFile(f.served, r) },
	}
}

// What two requests at a time do to one file, and the end of a connection or of
// the store during one of them. Over the network the moment cannot be chosen.
func TestOpenFileStates(t *testing.T) {
	for name, end := range map[string]func(f fakeStore){
		"the connection ends":    func(f fakeStore) { close(f.c.gone); f.c.releaseFiles() },
		"the store is replaced":  func(f fakeStore) { _ = f.c.s.ServeFiles(f.Files) },
		"the store is taken out": func(f fakeStore) { _ = f.c.s.ServeFiles(nil); f.c.releaseFiles() },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeStore(t)
			h, o := f.take()
			if err := o.begin(); err != nil {
				t.Fatal(err)
			}
			for name, do := range f.requests() {
				if _, err := do(Request{Offset: h}); !errors.Is(err, adscodec.CodeBusy) {
					t.Error(name, err)
				}
			}
			// A number for which a file is being opened, and a listing.
			n, ok1 := addHandle(f.served, f.c, filesOf, 9, nil)
			_, ok2 := addHandle(f.served, f.c, searchesOf, 9, &search{})
			if !ok1 || !ok2 {
				t.Fatal("no handle")
			}
			if _, err := f.requests()["read"](Request{Offset: n}); !errors.Is(err, adscodec.CodeInvalidIndexOffset) {
				t.Error("a handle that is not given out:", err)
			}
			end(f)
			if len(f.open) != 1 {
				t.Error("closed while it is in use")
			}
			if err := o.begin(); !errors.Is(err, adscodec.CodeInvalidIndexOffset) {
				t.Error(err)
			}
			if err := o.append([]byte("x")); err != nil { // the request that runs
				t.Error(err)
			}
			o.end()
			o.release()
			if len(f.open) != 0 {
				t.Error("not closed")
			}
			if f.setFile(f.c, n, o) {
				t.Error("a handle after the end")
			}
			dropHandle(f.served, f.c, filesOf, n)
			// A request that comes late does not touch the file.
			if _, err := f.try(adscodec.FileModeWrite); !errors.Is(err, adscodec.CodeNoMoreHandles) || len(f.open) != 0 {
				t.Error(err, len(f.open))
			}
			if info, err := f.root.Stat("a"); err != nil || info.Size() != 1 {
				t.Error(info, err)
			}
			if _, err := f.c.find(f.served, Request{ReadLength: adscodec.FileEntryLen, Offset: 1, Data: []byte("*")}); !errors.Is(err, adscodec.CodeNoMoreHandles) {
				t.Error(err)
			}
		})
	}
}

// The store ends while a file is being opened. The file is empty by then, so the
// answer is none that says that nothing happened.
func TestStoreEndsDuringOpen(t *testing.T) {
	f := newFakeStore(t)
	h, o := f.take()
	if err := errors.Join(o.append([]byte("old")), func() error { _, err := f.requests()["close"](Request{Offset: h}); return err }()); err != nil {
		t.Fatal(err)
	}
	f.Files.mu.Lock() // the request waits here, after it has its number
	done := make(chan error)
	go func() { _, err := f.try(adscodec.FileModeWrite); done <- err }()
	for n := 0; n == 0; time.Sleep(time.Millisecond) {
		f.mu.Lock()
		if h := f.conns[f.c]; h != nil {
			n = len(h.files)
		}
		f.mu.Unlock()
	}
	if err := f.c.s.ServeFiles(nil); err != nil {
		t.Error(err)
	}
	f.Files.mu.Unlock()
	if err := <-done; !errors.Is(err, adscodec.CodeDeviceError) || len(f.open) != 0 {
		t.Error(err, len(f.open))
	}
	if info, err := f.root.Stat("a"); err != nil || info.Size() != 0 {
		t.Error("the test wants an emptied file:", info, err)
	}
}

// Errors of the file system reach the client.
func TestFileErrors(t *testing.T) {
	f := newFakeStore(t)
	h, o := f.take()
	_ = o.file.Close()
	for _, name := range []string{"read", "write", "close"} {
		if _, err := f.requests()[name](Request{Offset: h, ReadLength: 1, Data: []byte("1")}); !errors.Is(err, adscodec.CodeDeviceError) || f.bytes != 0 {
			t.Error(name, err, f.bytes)
		}
	}
	if len(f.open) != 0 || f.c.h.memory.Load() != 0 {
		t.Error("not released")
	}
	h, o = f.take()
	_ = o.file.Close()
	name := filepath.Join(f.root.Name(), "a")
	if err := os.WriteFile(name, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	if o.file, err = os.OpenFile(name, os.O_WRONLY, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.requests()["read"](Request{Offset: h, ReadLength: 1}); !errors.Is(err, adscodec.CodeDeviceError) {
		t.Error(err)
	}
	if _, err := f.requests()["close"](Request{Offset: h}); err != nil {
		t.Error(err)
	}
}

// The numbers of handles start again, and one in use is left out.
func TestFileHandleNumbers(t *testing.T) {
	f := newFakeStore(t)
	f.c.lastFile.Store(lastFileHandle - firstFileHandle - 1)
	f.links[f.c.link] = &fileCount{searches: 1}
	f.conns[f.c] = &fileHandles{searches: map[uint32]*search{firstFileHandle: {}}, of: f.links[f.c.link]}
	for _, want := range []uint32{lastFileHandle, firstFileHandle + 1} {
		if h, ok := addHandle(f.served, f.c, searchesOf, 9, &search{}); !ok || h != want {
			t.Errorf("%#x, want %#x", h, want)
		}
	}
}

func FuzzMatches(f *testing.F) {
	f.Add("a*b?", "axxbc")
	f.Add("**", "")
	f.Add("*******************b", "aaaaaaaaaaaaaaaaaaaa")
	f.Fuzz(func(t *testing.T, pattern, name string) {
		if len(pattern) > 20 || len(name) > 20 {
			return
		}
		if got, want := matches(pattern, name), pattern == "*.*" || slowMatches(pattern, name); got != want {
			t.Fatalf("%q %q: %v, want %v", pattern, name, got, want)
		}
	})
}

// slowMatches is the definition, with a table of the answers for each rest of
// the pattern and of the name: without it, twenty stars take hours.
func slowMatches(pattern, name string) bool {
	fits := make([][]bool, len(pattern)+1)
	for p := len(pattern); p >= 0; p-- {
		fits[p] = make([]bool, len(name)+1)
		for n := len(name); n >= 0; n-- {
			switch more := n < len(name); {
			case p == len(pattern):
				fits[p][n] = !more
			case pattern[p] == '*':
				fits[p][n] = fits[p+1][n] || more && fits[p][n+1]
			default:
				fits[p][n] = more && (pattern[p] == '?' || pattern[p] == name[n]) && fits[p+1][n+1]
			}
		}
	}
	return fits[0][0]
}
