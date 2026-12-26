// SPDX-License-Identifier: MIT

package server_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/server"
)

// Requests at the same time for the last free handle: one gets it, and the
// others do not touch their files. The client takes this code for a promise that
// nothing changed.
func TestFileHandlesReserved(t *testing.T) {
	o := all
	o.Open = 1
	withFiles(t, o, func(t *testing.T, b *bench, f files) {
		const n = 8
		for range 50 {
			for i := range n {
				f.put(fmt.Sprint("f", i), "old")
			}
			var handles [n]uint32
			var errs [n]error
			var wg sync.WaitGroup
			for i := range n {
				wg.Go(func() { handles[i], errs[i] = f.tryOpen(modeWrite, fmt.Sprint("f", i)) })
			}
			wg.Wait()
			opened := 0
			for i, err := range errs {
				if err == nil {
					opened++
					f.has(fmt.Sprint("f", i), "")
					if err := f.close(handles[i]); err != nil {
						t.Error(err)
					}
					continue
				}
				code(t, "no handle", err, adscodec.CodeNoMoreHandles)
				f.has(fmt.Sprint("f", i), "old")
			}
			if opened != 1 {
				t.Fatalf("%d opened", opened)
			}
		}
		// A place comes back when opening fails.
		for range 3 {
			_, err := f.tryOpen(modeRead, "missing")
			code(t, "missing", err, adscodec.CodeNotFound)
		}
		_ = f.close(f.open(modeRead, "f0"))
	})
}

// The files and listings of a client end with the store that they are from.
func TestServeFilesReplaced(t *testing.T) {
	readOnly := server.FileOptions{}
	for name, replace := range map[string]func(b *bench, next *server.Files) error{
		"replaced": func(b *bench, next *server.Files) error { return b.ServeFiles(next) },
		"removed, and another one later": func(b *bench, next *server.Files) error {
			return errors.Join(b.ServeFiles(nil), b.ServeFiles(next))
		},
	} {
		t.Run(name, func(t *testing.T) {
			withFiles(t, all, func(t *testing.T, b *bench, f files) {
				f.put("a", "1")
				f.put("b", "2")
				w, r := f.open(modeAppend, "a"), f.open(modeRead, "b")
				e, err := f.do(adscodec.GroupFileFind, 1, "*", 324)
				if err != nil {
					t.Fatal(err)
				}
				entry, _ := adscodec.ParseFileEntry([]byte(e))

				next, err := server.OpenFiles(f.dir, readOnly)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = b.ServeFiles(nil); _ = next.Close() }()
				if err := replace(b, next); err != nil {
					t.Fatal(err)
				}
				code(t, "write", f.write(w, "more"), adscodec.CodeInvalidIndexOffset)
				_, err = f.read(r, 1)
				code(t, "read", err, adscodec.CodeInvalidIndexOffset)
				_, err = f.do(adscodec.GroupFileFind, entry.Handle, "", 324)
				code(t, "list", err, adscodec.CodeInvalidIndexOffset)
				code(t, "close", f.close(w), adscodec.CodeInvalidIndexOffset)
				f.has("a", "1")
				_, err = f.tryOpen(modeAppend, "a")
				code(t, "the new store is for reading", err, adscodec.CodeAccessDenied)
				// A handle of the new store is not one of the old.
				if h := f.open(modeRead, "a"); h == w || h == r {
					t.Error("a number is used again")
				}
			})
		})
	}
}

// Replacing a store closes what it had open: another server with the same one
// can use the files.
func TestServeFilesReleased(t *testing.T) {
	dir := t.TempDir()
	store, err := server.OpenFiles(dir, all)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		f.dir = dir
		if err := b.ServeFiles(store); err != nil {
			t.Fatal(err)
		}
		f.open(modeWrite, "a")
		_, err := f.tryOpen(modeWrite, "a")
		code(t, "in use", err, adscodec.CodeBusy)
		if err := b.ServeFiles(store); err != nil { // the same one again
			t.Fatal(err)
		}
		if err := f.close(f.open(modeWrite, "a")); err != nil {
			t.Error(err)
		}
		_ = b.ServeFiles(nil)
	})
}

// A file with two names can be read and not changed: its room could not be
// counted by name.
func TestFileHardLinks(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a", "c"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("1234"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(dir, "a"), filepath.Join(dir, "b")); err != nil {
		t.Fatal(err)
	}
	o := all
	o.Boot, o.TotalBytes = "", 14 // two bytes are left
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		store, err := server.OpenFiles(dir, o)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = b.ServeFiles(nil); _ = store.Close() }()
		if err := b.ServeFiles(store); err != nil {
			t.Fatal(err)
		}
		f.dir = dir
		for _, name := range []string{"a", "b"} {
			for _, mode := range []uint32{modeWrite, modeAppend, modeRead | plus} {
				_, err := f.tryOpen(mode, name)
				code(t, "open", err, adscodec.CodeInvalidAccess)
			}
			code(t, "delete", f.delete(0x80, name), adscodec.CodeInvalidAccess)
			code(t, "rename", f.rename(0x80, name, "d"), adscodec.CodeInvalidAccess)
			code(t, "replace", f.rename(0x180, "c", name), adscodec.CodeInvalidAccess)
			h := f.open(modeRead, name)
			if got, err := f.read(h, 9); err != nil || got != "1234" {
				t.Error(got, err)
			}
			_ = f.close(h)
			f.has(name, "1234")
		}
		f.has("c", "1234")
		// Nothing of that gave room back.
		h := f.open(modeAppend, "c")
		if err := f.write(h, "56"); err != nil {
			t.Error(err)
		}
		code(t, "the room is used up", f.write(h, "7"), adscodec.CodeNoMemory)
		_ = f.close(h)
		// With one name left it is a file as any other.
		if err := os.Remove(filepath.Join(dir, "b")); err != nil {
			t.Fatal(err)
		}
		if err := f.delete(0x80, "a"); err != nil {
			t.Error(err)
		}
	})
}

// The bytes that a read takes from the disk count, next to those of its answer,
// until the answer is made.
func TestFileReadMemory(t *testing.T) {
	const size = 1 << 20
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		f.put("big", strings.Repeat("x", size))
		h := f.open(modeRead, "big")
		_, err := f.read(h, size)
		code(t, "a buffer and an answer that do not fit together", err, adscodec.CodeNoMemory)
		_ = f.close(h)
		h = f.open(modeRead, "big")
		if got, err := f.read(h, size/2); err != nil || len(got) != size/2 {
			t.Error(len(got), err)
		}
		_ = f.close(h)
		// A buffer that does not fit is not made, and only what the file has counts.
		f.put("small", "1234")
		h = f.open(modeRead, "small")
		if got, err := f.read(h, size); err != nil || got != "1234" {
			t.Error(got, err)
		}
		_ = f.close(h)
	}, server.WithLimits(server.Limits{Memory: size * 3 / 2}))
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		f.put("big", strings.Repeat("x", size))
		h := f.open(modeRead, "big")
		_, err := f.read(h, size)
		code(t, "a buffer that does not fit", err, adscodec.CodeNoMemory)
		// The position is where it was.
		if got, err := f.read(h, 10); err != nil || len(got) != 10 {
			t.Error(got, err)
		}
		_ = f.close(h)
	}, server.WithLimits(server.Limits{Memory: size / 2}))
}
