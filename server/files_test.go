// SPDX-License-Identifier: MIT

package server_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
)

const (
	modeRead   = uint32(adscodec.FileModeRead | adscodec.FileModeBinary)
	modeWrite  = uint32(adscodec.FileModeWrite | adscodec.FileModeBinary)
	modeAppend = uint32(adscodec.FileModeAppend | adscodec.FileModeBinary)
	plus       = uint32(adscodec.FileModePlus)
	generic    = uint32(adscodec.FileRootGeneric) << 16
	boot       = uint32(adscodec.FileRootBoot) << 16
)

// files is a device whose requests about files a test sends one by one.
type files struct {
	*client.Device
	c   *client.Client
	t   *testing.T
	dir string
}

func (f files) do(group, offset uint32, data string, length int) (string, error) {
	b, err := f.ReadWrite(f.t.Context(), group, offset, length, []byte(data))
	return string(b), err
}

func (f files) open(mode uint32, path string) uint32 {
	f.t.Helper()
	h, err := f.tryOpen(mode, path)
	if err != nil {
		f.t.Fatalf("open %q: %v", path, err)
	}
	return h
}

func (f files) tryOpen(mode uint32, path string) (uint32, error) {
	b, err := f.do(adscodec.GroupFileOpen, mode, path, 4)
	if err != nil {
		return 0, err
	}
	return adscodec.ParseHandle([]byte(b))
}

func (f files) close(h uint32) error {
	_, err := f.do(adscodec.GroupFileClose, h, "", 0)
	return err
}

func (f files) write(h uint32, data string) error {
	_, err := f.do(adscodec.GroupFileWrite, h, data, 0)
	return err
}

func (f files) read(h uint32, n int) (string, error) {
	return f.do(adscodec.GroupFileRead, h, "", n)
}

func (f files) rename(mode uint32, from, to string) error {
	_, err := f.do(adscodec.GroupFileRename, mode, from+"\x00"+to+"\x00", 0)
	return err
}

func (f files) delete(mode uint32, path string) error {
	_, err := f.do(adscodec.GroupFileDelete, mode, path, 0)
	return err
}

func (f files) put(name, content string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f files) has(name, want string) {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		b = []byte("-")
	}
	if string(b) != want {
		f.t.Errorf("%s has %q, want %q", name, b, want)
	}
}

func (f files) names(pattern string) []string {
	f.t.Helper()
	entries, err := f.client().List(f.t.Context(), pattern)
	if err != nil {
		f.t.Errorf("list %q: %v", pattern, err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, string(e.Name))
	}
	return names
}

// client returns the client's own way to use the files, through the address
// that the test has.
func (f files) client() *client.Files { return f.c.SystemService(plc.NetID).Files() }

func withFiles(t *testing.T, opts server.FileOptions, test func(t *testing.T, b *bench, f files), more ...server.Option) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		store, err := server.OpenFiles(dir, opts)
		if err != nil {
			t.Fatal(err)
		}
		b := &bench{ln: pipe.Listen("192.0.2.10:48898")}
		b.Server, err = server.New(service, append(more, server.WithRoute(clientID, clientIP),
			server.WithEvents(func(e server.Event) { b.mu.Lock(); b.events = append(b.events, e); b.mu.Unlock() }))...)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.ServeFiles(store); err != nil {
			t.Fatal(err)
		}
		go func() { _ = b.Serve(b.ln) }()
		test(t, b, connect(t, b, dir))
		_ = b.Close()
		if err := errors.Join(b.Wait(context.Background()), store.Close()); err != nil {
			t.Error(err)
		}
		if s := b.Stats(); s.Memory != 0 || s.Connections != 0 || s.Handlers != 0 {
			t.Errorf("not released: %+v", s)
		}
	})
}

var service = ams.Addr{NetID: plc.NetID, Port: adscodec.PortSystemService}

// connect returns the files as another client has them.
func connect(t *testing.T, b *bench, dir string) files {
	t.Helper()
	c, err := client.Dial(t.Context(), "plc", client.WithDialer(b.ln.Dialer("192.0.2.20:5000")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(); <-c.Done() })
	return files{c.Device(service), c, t, dir}
}

var all = server.FileOptions{Write: true, Delete: true, Boot: "sub"}

func TestFileRequests(t *testing.T) {
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		h := f.open(modeWrite|generic, "a.txt")
		if h < 0x100 || h > 0xFFFF {
			t.Error("handle", h)
		}
		for _, s := range []string{"hello ", "", "world"} {
			if err := f.write(h, s); err != nil {
				t.Error(err)
			}
		}
		_, err := f.read(h, 9)
		code(t, "read what is open to write", err, adscodec.CodeInvalidAccess)
		if err := f.close(h); err != nil {
			t.Error(err)
		}
		f.has("a.txt", "hello world")
		for name, err := range map[string]error{"close": f.close(h), "write": f.write(h, "x")} {
			code(t, name+" after close", err, adscodec.CodeInvalidIndexOffset)
		}
		_, err = f.read(h, 1)
		code(t, "read after close", err, adscodec.CodeInvalidIndexOffset)

		// Paths with both separators, and the roots.
		f.put("sub/b.txt", "in sub")
		for mode, path := range map[uint32]string{modeRead: "sub/b.txt", modeRead | generic: `sub\b.txt`, modeRead | boot | uint32(adscodec.FileModeEnsureDir): "b.txt"} {
			h := f.open(mode, path)
			for _, want := range []string{"in s", "ub", "", ""} {
				if got, err := f.read(h, 4); err != nil || got != want {
					t.Errorf("%q %v, want %q", got, err, want)
				}
			}
			code(t, "write what is open to read", f.write(h, "x"), adscodec.CodeInvalidAccess)
			_ = f.close(h)
		}

		// Reading and writing at one position, and appending.
		h = f.open(modeRead|plus, "a.txt")
		if got, err := f.read(h, 6); err != nil || got != "hello " || f.write(h, "W") != nil {
			t.Error(got, err)
		}
		if got, err := f.read(h, 99); err != nil || got != "orld" {
			t.Error(got, err)
		}
		_ = f.close(h)
		f.has("a.txt", "hello World")
		h = f.open(modeAppend|plus, "a.txt")
		if got, err := f.read(h, 5); err != nil || got != "hello" || f.write(h, "!") != nil {
			t.Error(got, err)
		}
		if got, err := f.read(h, 5); err != nil || got != "" {
			t.Error(got, err)
		}
		_ = f.close(h)
		f.has("a.txt", "hello World!")
		_ = f.close(f.open(modeWrite|plus, "a.txt"))
		f.has("a.txt", "")
	})
}

func TestFileModesAndPaths(t *testing.T) {
	withFiles(t, server.FileOptions{Write: true, Delete: true}, func(t *testing.T, b *bench, f files) {
		f.put("a", "1")
		text := uint32(adscodec.FileModeText)
		for _, mode := range []uint32{0, 1, uint32(adscodec.FileModeRead) | text, modeRead | text, modeRead | 2, modeRead | 0x200, modeRead | 0x80,
			modeRead | 2<<16, modeRead | boot, modeRead | 5<<16, modeWrite | 1<<31} {
			_, err := f.tryOpen(mode, "a")
			code(t, fmt.Sprintf("mode %#x", mode), err, adscodec.CodeInvalidIndexOffset)
		}
		for _, p := range []string{"", "../a", "sub/../a", `..\a`, "/etc/passwd", `C:\a`, "a:b", "a\x00b", "missing/a", "nothing", strings.Repeat("a/", 128) + "a"} {
			_, err := f.tryOpen(modeRead, p)
			code(t, fmt.Sprintf("open %q", p), err, adscodec.CodeNotFound)
			code(t, fmt.Sprintf("delete %q", p), f.delete(0x80, p), adscodec.CodeNotFound)
		}
		_, err := f.tryOpen(modeWrite|uint32(adscodec.FileModeEnsureDir), "missing/a")
		code(t, "no directory is created", err, adscodec.CodeNotFound)
		for _, p := range []string{"sub", "."} {
			_, err := f.tryOpen(modeRead, p)
			code(t, "open "+p, err, adscodec.CodeInvalidAccess)
			code(t, "delete "+p, f.delete(0x81, p), adscodec.CodeInvalidAccess)
			code(t, "rename "+p, f.rename(0x180, p, "z"), adscodec.CodeInvalidAccess)
			code(t, "replace "+p, f.rename(0x180, "a", p), adscodec.CodeInvalidAccess)
		}
		_, err = f.do(adscodec.GroupFileOpen, modeRead, "a", 3)
		code(t, "no room for the handle", err, adscodec.CodeInvalidSize)
		code(t, "delete, mode", f.delete(2, "a"), adscodec.CodeInvalidIndexOffset)
		code(t, "rename, mode", f.rename(2, "a", "b"), adscodec.CodeInvalidIndexOffset)
		code(t, "rename, from", f.rename(0x80, "../a", "b"), adscodec.CodeNotFound)
		code(t, "rename, to", f.rename(0x80, "a", "../b"), adscodec.CodeNotFound)
		code(t, "rename, nothing", f.rename(0x80, "b", "c"), adscodec.CodeNotFound)
		_, err = f.do(adscodec.GroupFileRename, 0x80, "a", 0)
		code(t, "rename, one path", err, adscodec.CodeInvalidData)
		for g := uint32(124); g < 131; g++ {
			_, err := f.do(g, 0, "", 8)
			code(t, fmt.Sprint("group ", g), err, adscodec.CodeServiceNotSupported)
		}
		f.has("a", "1")
	})
}

func TestFileRename(t *testing.T) {
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		f.put("a", "a")
		f.put("b", "b")
		code(t, "the name exists", f.rename(0x80|generic, "a", "b"), adscodec.CodeExists)
		f.has("a", "a")
		f.has("b", "b")
		if err := f.rename(0x80, "a", "sub/c"); err != nil {
			t.Error(err)
		}
		f.has("a", "-")
		f.has("sub/c", "a")
		if err := f.rename(0x180, "sub/c", "b"); err != nil {
			t.Error(err)
		}
		f.has("b", "a")
		if err := f.rename(0x180, "b", "b"); err != nil {
			t.Error(err)
		}
		if err := f.delete(0x80|generic, "b"); err != nil {
			t.Error(err)
		}
		f.has("b", "-")
	})
}

// Of many renames to one name, without the flag to replace, one works.
func TestFileRenameRace(t *testing.T) {
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		const n = 20
		for i := range n {
			f.put(fmt.Sprint("from", i), fmt.Sprint(i))
		}
		var wg sync.WaitGroup
		worked := make(chan int, n)
		for i := range n {
			wg.Go(func() {
				if err := f.rename(0x80, fmt.Sprint("from", i), "to"); err == nil {
					worked <- i
				} else {
					code(t, "rename", err, adscodec.CodeExists)
				}
			})
		}
		wg.Wait()
		if len(worked) != 1 {
			t.Fatal(len(worked), "worked")
		}
		winner := <-worked
		f.has("to", fmt.Sprint(winner))
		for i := range n {
			if i != winner {
				f.has(fmt.Sprint("from", i), fmt.Sprint(i))
			}
		}
	})
}

func TestFilePermissions(t *testing.T) {
	for _, o := range []server.FileOptions{{}, {Write: true}, {Delete: true}} {
		withFiles(t, o, func(t *testing.T, b *bench, f files) {
			f.put("a", "1")
			_ = f.close(f.open(modeRead, "a"))
			for _, mode := range []uint32{modeWrite, modeAppend, modeRead | plus} {
				if h, err := f.tryOpen(mode, "a"); (err == nil) != o.Write || err != nil && !errors.Is(err, adscodec.CodeAccessDenied) {
					t.Error(o, mode, err)
				} else if err == nil {
					_ = f.close(h)
				}
			}
			if err := f.rename(0x80, "a", "b"); (err == nil) != o.Write || err != nil && !errors.Is(err, adscodec.CodeAccessDenied) {
				t.Error(o, err)
			}
			name := map[bool]string{true: "b", false: "a"}[o.Write]
			if err := f.delete(0x80, name); (err == nil) != o.Delete || err != nil && !errors.Is(err, adscodec.CodeAccessDenied) {
				t.Error(o, err)
			}
		})
	}
}

// One writer, or many readers, also under another name of the same file and
// from another connection.
func TestFilesInUse(t *testing.T) {
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		f.put("a", "1")
		if err := os.Link(filepath.Join(f.dir, "a"), filepath.Join(f.dir, "same")); err != nil {
			t.Fatal(err)
		}
		f.put("b", "2")
		other := connect(t, b, f.dir)
		busy := func(name string, reads bool) {
			t.Helper()
			for _, p := range []string{"a", "same"} {
				for _, mode := range []uint32{modeWrite, modeAppend, modeRead | plus} {
					_, err := other.tryOpen(mode, p)
					code(t, name, err, adscodec.CodeBusy)
				}
				code(t, name, other.delete(0x80, p), adscodec.CodeBusy)
				code(t, name, other.rename(0x80, p, "c"), adscodec.CodeBusy)
				code(t, name, other.rename(0x180, "b", p), adscodec.CodeBusy)
				h, err := other.tryOpen(modeRead, p)
				if reads && err != nil || !reads && !errors.Is(err, adscodec.CodeBusy) {
					t.Error(name, err)
				}
				if err == nil {
					_ = other.close(h)
				}
			}
		}
		h := f.open(modeRead, "a")
		busy("open to read", true)
		_ = f.close(h)
		// A file with two names cannot be opened to write. One that is open can get
		// a second name from another program.
		same := filepath.Join(f.dir, "same")
		if err := os.Remove(same); err != nil {
			t.Fatal(err)
		}
		h = f.open(modeAppend, "a")
		if err := os.Link(filepath.Join(f.dir, "a"), same); err != nil {
			t.Fatal(err)
		}
		busy("open to write", false)
		code(t, "a handle of another connection", other.close(h), adscodec.CodeInvalidIndexOffset)
		// The connection ends, and with it what it has open.
		_ = f.c.Close()
		<-f.c.Done()
		_ = os.Remove(same)
		waitFor(t, func() bool { h, err := other.tryOpen(modeWrite, "a"); _ = other.close(h); return err == nil })
		f.has("a", "")
	})
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for range 30_000 {
		if ok() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Error("waited in vain")
}

func TestFileLimits(t *testing.T) {
	o := all
	o.Open, o.Searches, o.FileBytes, o.TotalBytes, o.TotalFiles = 2, 2, 6, 10, 3
	withFiles(t, o, func(t *testing.T, b *bench, f files) {
		h1, h2 := f.open(modeWrite, "a"), f.open(modeWrite, "b")
		_, err := f.tryOpen(modeWrite, "c")
		code(t, "a third open file", err, adscodec.CodeNoMoreHandles)
		f.has("c", "-")
		if err := errors.Join(f.write(h1, "12345"), f.write(h2, "1234")); err != nil {
			t.Error(err)
		}
		code(t, "a file too long", f.write(h1, "67"), adscodec.CodeNoMemory)
		if err := f.write(h1, "6"); err != nil {
			t.Error(err)
		}
		code(t, "too much together", f.write(h2, "5"), adscodec.CodeNoMemory)
		_ = errors.Join(f.close(h1), f.close(h2))
		f.has("a", "123456")
		f.has("b", "1234")
		// Emptying, deleting and replacing give the room back.
		h := f.open(modeWrite, "a")
		if err := errors.Join(f.write(h, "123"), f.close(h), f.delete(0x80, "b")); err != nil {
			t.Error(err)
		}
		h = f.open(modeAppend, "c")
		if err := errors.Join(f.write(h, "123456"), f.close(h), f.rename(0x180, "c", "a")); err != nil {
			t.Error(err)
		}
		for _, p := range []string{"d", "e"} {
			_ = f.close(f.open(modeWrite, p))
		}
		_, err = f.tryOpen(modeWrite, "f")
		code(t, "a fourth file", err, adscodec.CodeNoMemory)
		f.has("f", "-")

		var searches []uint32
		for range 2 {
			b, err := f.do(adscodec.GroupFileFind, 1, "*", 324)
			if err != nil {
				t.Fatal(err)
			}
			e, _ := adscodec.ParseFileEntry([]byte(b))
			searches = append(searches, e.Handle)
		}
		_, err = f.do(adscodec.GroupFileFind, 1, "*", 324)
		code(t, "a third search", err, adscodec.CodeNoMoreHandles)
		for range 9 {
			_, err = f.do(adscodec.GroupFileFind, searches[0], "", 322)
		}
		code(t, "after the end", err, adscodec.CodeInvalidIndexOffset)
		if got := f.names("*"); len(got) != 4 {
			t.Error(got)
		}
	})
	for _, o := range []server.FileOptions{{Open: -1}, {TotalBytes: -1}, {Boot: "../x"}} {
		if _, err := server.OpenFiles(t.TempDir(), o); err == nil {
			t.Error(o)
		}
	}
	if _, err := server.OpenFiles(filepath.Join(t.TempDir(), "missing"), all); err == nil {
		t.Error("no directory")
	}
}

func TestFileList(t *testing.T) {
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		for i := range 150 {
			f.put(fmt.Sprintf("sub/n%03d.txt", i), "x")
		}
		f.put("Report.csv", "123")
		f.put("report2.csv", "1")
		for pattern, want := range map[string]int{"*": 3, "*.*": 3, "*.csv": 2, "R*": 1, "?eport*.csv": 2, "*2*": 1, "*.txt": 0, "sub/*": 150, `sub\n?0*.txt`: 20,
			"sub/n0*5*": 19, "sub": 1, "Report.csv": 1, "missing": 0, "Report.csv/*": 0, "s*/n*": 0, "**": 3, "report?.csv": 1, "Report.csv?": 0} {
			if got := f.names(pattern); len(got) != want {
				t.Errorf("%s: %d entries, want %d", pattern, len(got), want)
			}
		}
		// A list has the files and directories that are in a directory, and no "." or "..": the
		// test of AdsLib expects none from a TwinCAT device (docs/adr/0009). Without a match, and
		// without the directory, the first answer is 0x70C; the client tells the two apart.
		if err := os.Mkdir(filepath.Join(f.dir, "empty"), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := f.names("sub/*"); slices.Contains(got, ".") || slices.Contains(got, "..") || len(f.names("empty/*")) != 0 {
			t.Error(got)
		}
		for _, pattern := range []string{"empty/*", "missing/*"} {
			_, err := f.do(adscodec.GroupFileFind, 1, pattern, 324)
			code(t, pattern, err, adscodec.CodeNotFound)
		}
		if got, err := f.client().List(t.Context(), "missing/*"); !errors.Is(err, adscodec.CodeNotFound) || got != nil {
			t.Error(got, err)
		}
		e, err := f.client().Stat(t.Context(), "Report.csv")
		info, _ := os.Stat(filepath.Join(f.dir, "Report.csv"))
		if err != nil || e.Size != 3 || e.IsDir() || e.Modified.Sub(info.ModTime()).Abs() > time.Microsecond {
			t.Errorf("%+v %v", e, err)
		}
		if e, err := f.client().Stat(t.Context(), "sub"); err != nil || !e.IsDir() || e.Size != 0 {
			t.Errorf("%+v %v", e, err)
		}
		_, err = f.do(adscodec.GroupFileFind, 1, "*", 321)
		code(t, "no room", err, adscodec.CodeInvalidSize)
		if got, err := f.do(adscodec.GroupFileFind, 1, "sub", 322); err != nil || len(got) != 322 {
			t.Error(len(got), err)
		}
		for _, q := range []struct {
			offset uint32
			data   string
		}{{2, "*"}, {1, ""}, {4000, ""}} {
			_, err = f.do(adscodec.GroupFileFind, q.offset, q.data, 324)
			code(t, fmt.Sprint(q), err, adscodec.CodeInvalidIndexOffset)
		}
	})
}

// Links and special files are not followed, listed or replaced.
func TestFileLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need a privilege")
	}
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		outside := filepath.Join(t.TempDir(), "secret")
		if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.put("a", "1")
		for name, to := range map[string]string{"out": outside, "in": "a", "up": filepath.Dir(outside), `back\slash`: "a"} {
			if err := os.Symlink(to, filepath.Join(f.dir, name)); err != nil {
				t.Fatal(err)
			}
		}
		f.put(`x\y`, "1")
		f.put("x:y", "1")
		for _, name := range []string{"out", "in", "up"} {
			for _, mode := range []uint32{modeRead, modeWrite, modeAppend} {
				_, err := f.tryOpen(mode, name)
				code(t, "open "+name, err, adscodec.CodeInvalidAccess)
			}
			code(t, "replace "+name, f.rename(0x180, "a", name), adscodec.CodeInvalidAccess)
			code(t, "delete "+name, f.delete(0x80, name), adscodec.CodeInvalidAccess)
		}
		if _, err := f.tryOpen(modeRead, "up/secret"); err == nil {
			t.Error("a link led out of the directory")
		}
		if err := f.rename(0x80, "a", "up/a"); err == nil {
			t.Error("a link led out of the directory")
		}
		if got := f.names("*"); len(got) != 2 { // a and sub
			t.Error(got)
		}
		if got, err := f.client().List(t.Context(), "up/*"); !errors.Is(err, adscodec.CodeNotFound) || got != nil {
			t.Error(got, err)
		}
		if b, _ := os.ReadFile(outside); string(b) != "secret" {
			t.Error("changed")
		}
		// A file without permission.
		f.put("closed", "1")
		if err := os.Chmod(filepath.Join(f.dir, "closed"), 0); err != nil {
			t.Fatal(err)
		}
		if _, err := f.tryOpen(modeRead, "closed"); os.Getuid() != 0 {
			code(t, "permission", err, adscodec.CodeAccessDenied)
		}
	})
}

// Another program changes the directory at the same time.
func TestFilesOfOthers(t *testing.T) {
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		f.put("a", "1234")
		h := f.open(modeRead, "a")
		_ = os.Truncate(filepath.Join(f.dir, "a"), 2)
		if got, err := f.read(h, 9); err != nil || got != "12" {
			t.Error(got, err)
		}
		_ = os.Truncate(filepath.Join(f.dir, "a"), 0)
		if got, err := f.read(h, 9); err != nil || got != "" {
			t.Error(got, err)
		}
		_ = f.close(h)
		if err := f.delete(0x80, "a"); err != nil { // it was not counted
			t.Error(err)
		}
	})
}

func TestServeFiles(t *testing.T) {
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		none := func(context.Context, server.Request) ([]byte, error) { return []byte{1, 2, 3, 4}, nil }
		if err := b.HandleChange(adscodec.GroupFileOpen, none); err == nil {
			t.Error("a handler for a group of files")
		}
		if err := b.HandleRead(adscodec.GroupSystemState, none); err != nil {
			t.Error(err)
		}
		h := f.open(modeWrite, "a")
		_ = f.write(h, "x")
		if _, err := f.read(h, 1); err == nil {
			t.Error("read")
		}
		_ = f.close(h)
		// Only what can change something is a change.
		b.mu.Lock()
		var changes []uint32
		for _, e := range b.events {
			if e.Kind == server.ChangeDone {
				changes = append(changes, e.Group)
			}
		}
		b.mu.Unlock()
		if fmt.Sprint(changes) != "[120 123]" {
			t.Error(changes)
		}
		store, err := server.OpenFiles(f.dir, all)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = store.Close() }()
		if err := b.ServeFiles(nil); err != nil {
			t.Error(err)
		}
		_, err = f.tryOpen(modeRead, "a")
		if err == nil {
			t.Error("files are still served")
		}
		if err := b.HandleChange(adscodec.GroupFileOpen, none); err != nil {
			t.Error(err)
		}
		if err := b.ServeFiles(store); err == nil {
			t.Error("files in place of a handler")
		}
	})
}

// Close of the store while a client uses it.
func TestFilesClosed(t *testing.T) {
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		store, err := server.OpenFiles(f.dir, all)
		if err != nil {
			t.Fatal(err)
		}
		_ = b.ServeFiles(store)
		f.put("a", "1")
		h := f.open(modeRead, "a")
		_ = store.Close()
		_, err = f.tryOpen(modeRead, "a")
		code(t, "open", err, adscodec.CodeDeviceError)
		_, err = f.do(adscodec.GroupFileFind, 1, "a", 324)
		code(t, "find", err, adscodec.CodeDeviceError)
		if got, err := f.read(h, 1); err != nil || got != "1" {
			t.Error(got, err)
		}
		if err := f.close(h); err != nil {
			t.Error(err)
		}
	})
}

// A device that leaves its router closes the files of its clients.
func TestFilesRouter(t *testing.T) {
	dir := t.TempDir()
	route(t, nil, func(t *testing.T, r *routed) {
		store, err := server.OpenFiles(dir, all)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = store.Close() }()
		add := func(port uint16) ams.Addr {
			a := ams.Addr{NetID: plc.NetID, Port: port}
			s, err := server.New(a)
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(s.ServeFiles(store), r.Add(s)); err != nil {
				t.Fatal(err)
			}
			return a
		}
		a, b := add(10000), add(10001)
		c := r.client(t)
		defer func() { _ = c.Close(); <-c.Done() }()
		one, two := files{c.Device(a), c, t, dir}, files{c.Device(b), c, t, dir}
		one.open(modeWrite, "a")
		_, err = one.do(adscodec.GroupFileFind, 1, "*", 324)
		if err != nil {
			t.Error(err)
		}
		_, err = two.tryOpen(modeWrite, "a")
		code(t, "open at the other device", err, adscodec.CodeBusy)
		if err := r.Remove(a); err != nil {
			t.Error(err)
		}
		waitFor(t, func() bool { h, err := two.tryOpen(modeWrite, "a"); _ = two.close(h); return err == nil })
	})
}

// Clients that have closed their files leave nothing behind, also when the router
// forgets them.
func TestFilesOfForgottenClients(t *testing.T) {
	dir := t.TempDir()
	withLocal(t, []server.Option{server.WithLimits(server.Limits{Clients: 8})}, func(t *testing.T, r localRouter) {
		store, err := server.OpenFiles(dir, all)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = store.Close() }()
		s := device(t, ams.Addr{NetID: plc.NetID, Port: 10000}, 1)
		if err := errors.Join(s.ServeFiles(store), r.Add(s)); err != nil {
			t.Fatal(err)
		}
		conn, err := r.ln.Dialer("192.0.2.20:50000")(t.Context(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		p := play(t, conn)
		for port := range uint16(50) {
			from := ams.Addr{NetID: source.NetID, Port: port}
			open, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupFileOpen, Offset: modeWrite, ReadLength: 4, Data: []byte("a")}.Append(nil)
			got, b := p.ask(from, s.Addr(), adscodec.CmdReadWrite, 1, open)
			if got != adscodec.CodeOK {
				t.Fatal(port, got)
			}
			end, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupFileClose, Offset: binary.LittleEndian.Uint32(b[4:])}.Append(nil)
			if got, _ := p.ask(from, s.Addr(), adscodec.CmdReadWrite, 2, end); got != adscodec.CodeOK {
				t.Fatal(port, got)
			}
		}
		if n := s.FileOwners(); n != 0 {
			t.Errorf("%d clients are remembered", n)
		}
		_ = p.Close()
	})
}

// The limits for open files and listings are those of a connection, whatever the
// source ports of its requests are.
func TestFileLimitCountsForConnection(t *testing.T) {
	o := all
	o.Open, o.Searches = 2, 2
	withFiles(t, o, func(t *testing.T, b *bench, f files) {
		f.put("a", "1")
		connect := func() rawProgram {
			conn, err := b.ln.Dialer("192.0.2.20:5001")(t.Context(), "", "")
			if err != nil {
				t.Fatal(err)
			}
			return play(t, conn)
		}
		from := func(port uint16) ams.Addr { return ams.Addr{NetID: clientID, Port: port} }
		open := func(p rawProgram, port uint16) (adscodec.ReturnCode, uint32) {
			d, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupFileOpen, Offset: modeRead, ReadLength: 4, Data: []byte("a")}.Append(nil)
			got, b := p.ask(from(port), service, adscodec.CmdReadWrite, 1, d)
			if got != adscodec.CodeOK {
				return got, 0
			}
			return got, binary.LittleEndian.Uint32(b[4:])
		}
		list := func(p rawProgram, port uint16) adscodec.ReturnCode {
			d, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupFileFind, Offset: 1, ReadLength: 324, Data: []byte("*")}.Append(nil)
			got, _ := p.ask(from(port), service, adscodec.CmdReadWrite, 2, d)
			return got
		}
		p := connect()
		_, first := open(p, 1)
		if got, _ := open(p, 2); got != adscodec.CodeOK {
			t.Error("a second file:", got)
		}
		for _, port := range []uint16{3, 1} {
			if got, _ := open(p, port); got != adscodec.CodeNoMoreHandles {
				t.Errorf("a third file, from port %d: %v", port, got)
			}
		}
		if got := b.FilesOfLinks(); got != [2]int{2, 0} {
			t.Error("open files and listings of the connection:", got)
		}
		for _, port := range []uint16{4, 5} {
			if got := list(p, port); got != adscodec.CodeOK {
				t.Error("listing", port, got)
			}
		}
		if got := list(p, 6); got != adscodec.CodeNoMoreHandles {
			t.Error("a third listing:", got)
		}
		// Another connection has its own, and a file that is closed makes room.
		other := connect()
		if got, _ := open(other, 3); got != adscodec.CodeOK {
			t.Error("another connection:", got)
		}
		end, _ := adscodec.ReadWriteRequest{Group: adscodec.GroupFileClose, Offset: first}.Append(nil)
		if got, _ := p.ask(from(1), service, adscodec.CmdReadWrite, 3, end); got != adscodec.CodeOK {
			t.Error("close:", got)
		}
		if got, _ := p.ask(from(1), service, adscodec.CmdReadWrite, 3, end); got == adscodec.CodeOK {
			t.Error("closed twice")
		}
		if got, _ := open(p, 3); got != adscodec.CodeOK {
			t.Error("after a close:", got)
		}
		if got := b.FilesOfLinks(); got != [2]int{3, 2} {
			t.Error("open files and listings:", got)
		}
		// What a client had is free when it is released, and all with the connection.
		released := false
		for _, c := range b.Clients() {
			if c.Client == from(4) {
				released = b.ReleaseClient(c.ConnID, c.Client)
			}
		}
		if !released {
			t.Error("no client to release")
		}
		synctest.Wait()
		if got := list(p, 6); got != adscodec.CodeOK {
			t.Error("after a release:", got)
		}
		_, _ = p.Close(), other.Close()
		synctest.Wait()
		if got := b.FilesOfLinks(); got != [2]int{} || b.FileOwners() != 0 {
			t.Error("after the connections:", got, b.FileOwners())
		}
	})
}

// Many clients upload to the same names, each content whole or not there.
func TestFilesTogether(t *testing.T) {
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		var wg sync.WaitGroup
		for i := range 8 {
			own := connect(t, b, f.dir)
			wg.Go(func() {
				for n := range 10 {
					content := strings.Repeat(fmt.Sprint(i), 1000+n)
					_, err := own.client().WriteFile(t.Context(), fmt.Sprint("f", n%3), strings.NewReader(content), client.WriteOptions{Overwrite: true})
					if err != nil && !errors.Is(err, adscodec.CodeBusy) {
						t.Error(err)
					}
					var got bytes.Buffer
					if _, err := own.client().ReadFile(t.Context(), fmt.Sprint("f", (n+1)%3), &got, client.ReadOptions{AllowGrowing: true}); err == nil {
						if b := got.Bytes(); len(b) < 1000 || len(bytes.Trim(b, string(b[:1]))) != 0 {
							t.Error("a mixture of two files")
						}
					}
				}
			})
		}
		wg.Wait()
		for _, name := range f.names("*") {
			if !strings.HasPrefix(name, "f") && !strings.HasPrefix(name, "ads-") && name != "sub" {
				t.Error(name)
			}
		}
	})
}

// Directories in which a client may not do everything.
func TestFileDirectoryPermissions(t *testing.T) {
	if os.Getuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("permissions do not hold for root, and Windows has others")
	}
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		mode := func(m os.FileMode) {
			if err := os.Chmod(filepath.Join(f.dir, "sub"), m); err != nil {
				t.Fatal(err)
			}
		}
		defer mode(0o700)
		f.put("sub/a", "1")
		mode(0o500) // the new name can be made, and the old one not removed
		code(t, "rename", f.rename(0x80, "sub/a", "b"), adscodec.CodeAccessDenied)
		f.has("sub/a", "1")
		f.has("b", "-")
		mode(0o300)
		_, err := f.do(adscodec.GroupFileFind, 1, "sub/*", 324)
		code(t, "list", err, adscodec.CodeAccessDenied)
		if _, err := server.OpenFiles(f.dir, all); !errors.Is(err, os.ErrPermission) {
			t.Error(err)
		}
	})
}

// Clients tells what each client has open.
func TestClientsWithFiles(t *testing.T) {
	withFiles(t, all, func(t *testing.T, b *bench, f files) {
		f.put("a", "1")
		h := f.open(modeRead|plus, "a")
		if c := b.Clients(); len(c) != 1 || c[0].Files != 1 || c[0].Client != f.c.LocalAddr() || c[0].Device != service {
			t.Errorf("%+v", c)
		}
		if err := f.close(h); err != nil {
			t.Error(err)
		}
		if c := b.Clients(); len(c) != 1 || c[0].Files != 0 {
			t.Errorf("%+v", c)
		}
	})
}
