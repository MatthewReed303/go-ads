// SPDX-License-Identifier: MIT

package client_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/measure"
	"github.com/otfabric/go-ads/internal/pipe"
	"github.com/otfabric/go-ads/server"
)

// relay is a system service that passes requests about files on to a server
// with a real directory. A test can do something else to a request, and then
// look at what the directory has.
type relay struct {
	dir   string
	files *client.Files // through the relay
	c     *client.Client
	conns []net.Conn

	mu    sync.Mutex
	hook  func(n int, r server.Request, pass func(server.Request) ([]byte, error)) ([]byte, error)
	n     int
	trace []uint32 // the index groups of the requests
	paths []string // of the requests that began a list
}

type listener struct {
	net.Listener
	r *relay
}

func (l listener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.r.mu.Lock()
		l.r.conns = append(l.r.conns, c)
		l.r.mu.Unlock()
	}
	return c, err
}

// cut ends the connection of the client.
func (r *relay) cut() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.conns {
		_ = c.Close()
	}
}

func (r *relay) set(hook func(n int, q server.Request, pass func(server.Request) ([]byte, error)) ([]byte, error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hook, r.n, r.trace, r.paths = hook, 0, nil, nil
}

func (r *relay) put(t testing.TB, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// content returns what a file has, or "-" when there is none.
func (r *relay) content(name string) string {
	b, err := os.ReadFile(filepath.Join(r.dir, name))
	if err != nil {
		return "-"
	}
	return string(b)
}

func (r *relay) temporary() []string {
	names, _ := filepath.Glob(filepath.Join(r.dir, "ads-*.tmp"))
	return names
}

var fileGroups = []uint32{adscodec.GroupFileOpen, adscodec.GroupFileClose, adscodec.GroupFileRead, adscodec.GroupFileWrite,
	adscodec.GroupFileDelete, adscodec.GroupFileRename, adscodec.GroupFileFind}

func serviceAddr(id ams.NetID) ams.Addr {
	return ams.Addr{NetID: id, Port: adscodec.PortSystemService}
}

// newRelay has to be called in a bubble of synctest.
func newRelay(t *testing.T, dir string, opts ...client.Option) *relay {
	t.Helper()
	const at = "192.0.2.10:48898"
	serve := func(l func(net.Listener) net.Listener) (*server.Server, *pipe.Listener) {
		s, err := server.New(serviceAddr(plcAddr.NetID), server.WithRoute(gatewayID, netip.MustParseAddr("192.0.2.20")))
		if err != nil {
			t.Fatal(err)
		}
		ln := pipe.Listen(at)
		t.Cleanup(func() { _ = s.Close(); <-s.Done() })
		go func() { _ = s.Serve(l(ln)) }()
		return s, ln
	}
	dial := func(ln *pipe.Listener, opts ...client.Option) *client.Client {
		c, err := client.Dial(t.Context(), "plc", append(opts, client.WithDialer(ln.Dialer("192.0.2.20:5000")))...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close(); <-c.Done() })
		return c
	}
	inner, innerLn := serve(func(l net.Listener) net.Listener { return l })
	files, err := server.OpenFiles(dir, server.FileOptions{Write: true, Delete: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	if err := inner.ServeFiles(files); err != nil {
		t.Fatal(err)
	}
	store := dial(innerLn).Device(serviceAddr(plcAddr.NetID))
	pass := func(q server.Request) ([]byte, error) {
		b, err := store.ReadWrite(context.Background(), q.Group, q.Offset, q.ReadLength, q.Data)
		var code adscodec.ReturnCode
		if errors.As(err, &code) {
			return nil, code
		}
		return b, err
	}
	r := &relay{dir: dir}
	outer, outerLn := serve(func(l net.Listener) net.Listener { return listener{l, r} })
	for _, g := range fileGroups {
		err := outer.HandleChange(g, func(_ context.Context, q server.Request) ([]byte, error) {
			r.mu.Lock()
			n, hook := r.n, r.hook
			r.n++
			r.trace = append(r.trace, q.Group)
			if q.Group == adscodec.GroupFileFind && len(q.Data) > 0 {
				r.paths = append(r.paths, string(q.Data))
			}
			r.mu.Unlock()
			if hook == nil {
				return pass(q)
			}
			return hook(n, q, pass)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	r.c = dial(outerLn, opts...)
	r.files = r.c.SystemService(plcAddr.NetID).Files()
	return r
}

func withRelay(t *testing.T, test func(t *testing.T, r *relay), opts ...client.Option) {
	t.Helper()
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) { test(t, newRelay(t, dir, opts...)) })
}

var smallBlocks = client.WithLimits(client.Limits{FileBlock: 4})

func TestFiles(t *testing.T) {
	withRelay(t, func(t *testing.T, r *relay) {
		ctx, f := t.Context(), r.files
		const text = "0123456789"
		rep, err := f.WriteFile(ctx, "a.txt", iotest.OneByteReader(strings.NewReader(text)), client.WriteOptions{})
		want := client.FileReport{Sent: 10, Acknowledged: 10, Verified: 10, Verification: client.VerificationSHA256, SHA256: sha256.Sum256([]byte(text)), Target: client.FileChanged}
		if err != nil || rep != want || r.content("a.txt") != text {
			t.Errorf("%+v %v", rep, err)
		}
		if rep, err = f.WriteFile(ctx, "a.txt", strings.NewReader("x"), client.WriteOptions{}); !errors.Is(err, client.ErrFileExists) || rep != (client.FileReport{}) {
			t.Error(rep, err)
		}
		if r.set(nil); r.content("a.txt") != text {
			t.Error("changed")
		}
		rep, err = f.WriteFile(ctx, "a.txt", strings.NewReader("new"), client.WriteOptions{Overwrite: true, VerifySizeOnly: true})
		want = client.FileReport{Sent: 3, Acknowledged: 3, Verification: client.VerificationSize, SHA256: sha256.Sum256([]byte("new")), Target: client.FileChanged}
		if err != nil || rep != want || r.content("a.txt") != "new" {
			t.Errorf("%+v %v", rep, err)
		}
		for i, o := range []client.AppendOptions{{}, {VerifySizeOnly: true}} {
			if rep, err = f.AppendFile(ctx, "a.txt", strings.NewReader("+more"), o); err != nil || rep.Sent != 5 || rep.Target != client.FileChanged || rep.Verified != int64(5-5*i) {
				t.Errorf("%+v %v", rep, err)
			}
		}
		if rep, err = f.AppendFile(ctx, "a.txt", strings.NewReader(""), client.AppendOptions{}); err != nil || rep.Target != client.FileUnchanged || rep.Verification != client.VerificationSHA256 {
			t.Errorf("%+v %v", rep, err)
		}
		if rep, err = f.AppendFile(ctx, "b.txt", strings.NewReader(""), client.AppendOptions{}); err != nil || rep.Target != client.FileChanged || r.content("b.txt") != "" {
			t.Errorf("%+v %v", rep, err)
		}
		for _, o := range []client.ReadOptions{{}, {AllowGrowing: true}} {
			var b bytes.Buffer
			if n, err := f.ReadFile(ctx, "a.txt", &b, o); err != nil || n != 13 || b.String() != "new+more+more" {
				t.Error(n, err, b.String())
			}
		}
		if err := os.Mkdir(filepath.Join(r.dir, "dir"), 0o700); err != nil {
			t.Fatal(err)
		}
		entries, err := f.List(ctx, "*")
		if err != nil || len(entries) != 3 {
			t.Error(entries, err)
		}
		if entries, err = f.List(ctx, "z*"); err != nil || len(entries) != 0 {
			t.Error(entries, err)
		}
		if e, err := f.Stat(ctx, "a.txt"); err != nil || e.Size != 13 || e.IsDir() {
			t.Error(e, err)
		}
		if err := f.RenameFile(ctx, "a.txt", "b.txt", client.RenameOptions{}); !errors.Is(err, adscodec.CodeExists) || r.content("b.txt") != "" {
			t.Error(err)
		}
		if err := f.RenameFile(ctx, "a.txt", `dir\c.txt`, client.RenameOptions{}); err != nil || r.content("dir/c.txt") != "new+more+more" || r.content("a.txt") != "-" {
			t.Error(err)
		}
		if err := f.RenameFile(ctx, "dir/c.txt", "b.txt", client.RenameOptions{Overwrite: true}); err != nil || r.content("b.txt") != "new+more+more" {
			t.Error(err)
		}
		if err := f.DeleteFile(ctx, "b.txt"); err != nil || r.content("b.txt") != "-" {
			t.Error(err)
		}
		if _, err := f.WriteFile(ctx, "dir/up.txt", strings.NewReader("u"), client.WriteOptions{}); err != nil || r.content("dir/up.txt") != "u" {
			t.Error(err)
		}
	}, smallBlocks)
}

// Nothing is sent, or only the lookup, for what the client refuses itself.
func TestFilesRefused(t *testing.T) {
	withRelay(t, func(t *testing.T, r *relay) {
		ctx, f := t.Context(), r.files
		if err := os.Mkdir(filepath.Join(r.dir, "dir"), 0o700); err != nil {
			t.Fatal(err)
		}
		r.put(t, "a", "123456789")
		ops := map[string]func(path string) error{
			"read": func(p string) error { _, err := f.ReadFile(ctx, p, io.Discard, client.ReadOptions{}); return err },
			"write": func(p string) error {
				_, err := f.WriteFile(ctx, p, strings.NewReader("x"), client.WriteOptions{Overwrite: true})
				return err
			},
			"append": func(p string) error {
				_, err := f.AppendFile(ctx, p, strings.NewReader("x"), client.AppendOptions{})
				return err
			},
			"delete": func(p string) error { return f.DeleteFile(ctx, p) },
			"rename": func(p string) error { return f.RenameFile(ctx, p, "z", client.RenameOptions{Overwrite: true}) },
		}
		for name, op := range ops {
			for _, p := range []string{"", "a*", "caf\u00e9", strings.Repeat("a", 256)} {
				r.set(nil)
				if err := op(p); !errors.Is(err, client.ErrNotSent) || !errors.Is(err, adscodec.ErrValue) || len(r.trace) != 0 {
					t.Errorf("%s %q: %v, %d requests", name, p, err, len(r.trace))
				}
			}
			r.set(nil)
			err := op("dir")
			if !errors.Is(err, client.ErrDirectory) || len(r.trace) != 2 {
				t.Errorf("%s: %v, requests %v", name, err, r.trace)
			}
			var e *client.FileError
			if errors.As(err, &e) != (name != "read") || e != nil && (e.Op != name || e.Path != "dir" || e.Report.Target != client.FileUnchanged) {
				t.Errorf("%s: %+v", name, e)
			}
		}
		r.set(nil)
		if _, err := f.WriteFile(ctx, strings.Repeat("d", 230)+"/a", strings.NewReader("x"), client.WriteOptions{}); !errors.Is(err, client.ErrNotSent) || len(r.trace) != 0 {
			t.Error("no room for the temporary name:", err)
		}
		if err := f.RenameFile(ctx, "a", "b?", client.RenameOptions{}); !errors.Is(err, client.ErrNotSent) || len(r.trace) != 0 {
			t.Error(err)
		}
		if _, err := f.List(ctx, ""); !errors.Is(err, client.ErrNotSent) || len(r.trace) != 0 {
			t.Error(err)
		}
		// The limit of 8 bytes.
		if _, err := f.AppendFile(ctx, "a", strings.NewReader("x"), client.AppendOptions{}); !errors.Is(err, client.ErrLimit) || r.content("a") != "123456789" {
			t.Error(err)
		}
		if _, err := f.ReadFile(ctx, "a", io.Discard, client.ReadOptions{}); !errors.Is(err, client.ErrLimit) {
			t.Error(err)
		}
		if rep, err := f.WriteFile(ctx, "b", strings.NewReader("123456789"), client.WriteOptions{}); !errors.Is(err, client.ErrLimit) || rep.Temporary != "" || rep.Target != client.FileUnchanged || len(r.temporary()) != 0 {
			t.Errorf("%+v %v", rep, err)
		}
		if _, err := f.ReadFile(ctx, "a", iotestWriter{}, client.ReadOptions{AllowGrowing: true}); !errors.Is(err, io.ErrClosedPipe) {
			t.Error(err)
		}
		if rep, err := f.WriteFile(ctx, "b", iotest.ErrReader(io.ErrClosedPipe), client.WriteOptions{}); !errors.Is(err, io.ErrClosedPipe) || rep.Temporary != "" || len(r.temporary()) != 0 {
			t.Errorf("%+v %v", rep, err)
		}
	}, client.WithLimits(client.Limits{FileBlock: 4, FileBytes: 8}))
}

type iotestWriter struct{}

func (iotestWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// change is an operation that changes a file, with what it leaves.
type change struct {
	name          string
	before, after string // of the target; "-" is no file
	do            func(ctx context.Context, f *client.Files) (client.FileReport, error)
}

const newContent = "0123456789" // three blocks of 4 bytes

var changes = []change{
	{"write", "-", newContent, func(ctx context.Context, f *client.Files) (client.FileReport, error) {
		return f.WriteFile(ctx, "target", strings.NewReader(newContent), client.WriteOptions{})
	}},
	{"overwrite", "old", newContent, func(ctx context.Context, f *client.Files) (client.FileReport, error) {
		return f.WriteFile(ctx, "target", strings.NewReader(newContent), client.WriteOptions{Overwrite: true})
	}},
	{"write, size only", "old", newContent, func(ctx context.Context, f *client.Files) (client.FileReport, error) {
		return f.WriteFile(ctx, "target", strings.NewReader(newContent), client.WriteOptions{Overwrite: true, VerifySizeOnly: true})
	}},
	{"append", "old", "old" + newContent, func(ctx context.Context, f *client.Files) (client.FileReport, error) {
		return f.AppendFile(ctx, "target", strings.NewReader(newContent), client.AppendOptions{})
	}},
	{"append, size only", "old", "old" + newContent, func(ctx context.Context, f *client.Files) (client.FileReport, error) {
		return f.AppendFile(ctx, "target", strings.NewReader(newContent), client.AppendOptions{VerifySizeOnly: true})
	}},
	{"append, new", "-", newContent, func(ctx context.Context, f *client.Files) (client.FileReport, error) {
		return f.AppendFile(ctx, "target", strings.NewReader(newContent), client.AppendOptions{})
	}},
	{"delete", "old", "-", func(ctx context.Context, f *client.Files) (client.FileReport, error) {
		return reportOf(f.DeleteFile(ctx, "target"))
	}},
	{"rename", "old", "-", func(ctx context.Context, f *client.Files) (client.FileReport, error) {
		return reportOf(f.RenameFile(ctx, "target", "other", client.RenameOptions{}))
	}},
}

func reportOf(err error) (client.FileReport, error) {
	var e *client.FileError
	if errors.As(err, &e) {
		return e.Report, err
	}
	return client.FileReport{Target: client.FileChanged}, err
}

type passing = func(server.Request) ([]byte, error)

// faults are what can happen to one request.
var faults = []struct {
	name string
	do   func(r *relay, q server.Request, pass passing) ([]byte, error)
}{
	{"connection lost before", func(r *relay, q server.Request, _ passing) ([]byte, error) { r.cut(); return nil, nil }},
	{"connection lost during", func(r *relay, q server.Request, pass passing) ([]byte, error) {
		if q.Group == adscodec.GroupFileWrite { // half of the block arrived
			q.Data = q.Data[:len(q.Data)/2]
			_, _ = pass(q)
		}
		r.cut()
		return nil, nil
	}},
	{"connection lost after", func(r *relay, q server.Request, pass passing) ([]byte, error) {
		_, _ = pass(q)
		r.cut()
		return nil, nil
	}},
	{"not answered in time", func(_ *relay, q server.Request, pass passing) ([]byte, error) {
		_, _ = pass(q)
		time.Sleep(6 * time.Second)
		return nil, nil
	}},
	{"refused as not supported", func(*relay, server.Request, passing) ([]byte, error) { return nil, adscodec.CodeServiceNotSupported }},
	{"error without effect", func(*relay, server.Request, passing) ([]byte, error) { return nil, adscodec.CodeDeviceError }},
	{"error after the effect", func(_ *relay, q server.Request, pass passing) ([]byte, error) {
		_, _ = pass(q)
		return nil, adscodec.CodeDeviceError
	}},
	{"not found after the effect", func(_ *relay, q server.Request, pass passing) ([]byte, error) {
		// For opening a file, Beckhoff documents that there is none then. The
		// client relies on that (ADR 0009, point 17), so it is refused here.
		if q.Group != adscodec.GroupFileOpen {
			_, _ = pass(q)
		}
		return nil, adscodec.CodeNotFound
	}},
}

// Each fault, at each request of each operation: the report must agree with what
// the directory has afterwards.
func TestFileFaults(t *testing.T) {
	t.Parallel()
	for _, op := range changes {
		t.Run(op.name, func(t *testing.T) {
			t.Parallel()
			requests := 1
			for at := 0; at < requests; at++ {
				for _, fault := range faults {
					var group uint32
					name := fmt.Sprintf("%d/%s", at, fault.name)
					t.Run(name, func(t *testing.T) {
						withRelay(t, func(t *testing.T, r *relay) {
							if op.before != "-" {
								r.put(t, "target", op.before)
							}
							r.set(nil)
							if at == 0 { // count the requests of a good run
								if _, err := op.do(t.Context(), r.files); err != nil || r.content("target") != op.after {
									t.Fatal(err)
								}
								requests = len(r.trace)
								_ = os.Remove(filepath.Join(r.dir, "target"))
								_ = os.Remove(filepath.Join(r.dir, "other"))
								if op.before != "-" {
									r.put(t, "target", op.before)
								}
							}
							r.set(func(n int, q server.Request, pass passing) ([]byte, error) {
								if n != at {
									return pass(q)
								}
								group = q.Group
								return fault.do(r, q, pass)
							})
							rep, err := op.do(t.Context(), r.files)
							synctest.Wait()
							check(t, r, op, group, rep, err)
						}, smallBlocks)
					})
				}
			}
			if requests < 3 {
				t.Errorf("%s: %d requests", op.name, requests)
			}
		})
	}
}

func check(t *testing.T, r *relay, op change, group uint32, rep client.FileReport, err error) {
	t.Helper()
	got := r.content("target")
	fail := func(what string) {
		t.Helper()
		t.Errorf("%s at group %d: target %q, was %q, report %+v, %v", what, group, got, op.before, rep, err)
	}
	if err == nil && got != op.after {
		fail("success without the content")
	}
	if e := new(client.FileError); err != nil && (!errors.As(err, &e) || e.Report != rep) {
		fail("another report in the error")
	}
	switch {
	case rep.Target == client.FileUnchanged && got != op.before:
		fail("not unchanged")
	case rep.Target == client.FileChanged && got == op.before:
		fail("not changed")
	case strings.Contains(op.name, "write") && got != op.before && got != op.after:
		fail("a part of the content")
	}
	if rep.Acknowledged > rep.Sent || rep.Verified > rep.Acknowledged || rep.Verified != 0 && rep.Verification != client.VerificationSHA256 {
		fail("counts")
	}
	for _, left := range r.temporary() {
		if filepath.Base(left) != rep.Temporary {
			fail("a temporary file without a name in the report: " + left)
		}
	}
	// An error that changes nothing for certain has to be told from the others.
	if err != nil && rep.Target == client.FileUnchanged && (group == adscodec.GroupFileRename || group == adscodec.GroupFileDelete) &&
		!errors.Is(err, adscodec.CodeServiceNotSupported) {
		fail("unchanged after a request that can change it")
	}
}

// The device says that it wrote everything, and did not.
func TestFileSilentFaults(t *testing.T) {
	silent := map[string]func(q server.Request, pass passing) ([]byte, error){
		"short": func(q server.Request, pass passing) ([]byte, error) {
			q.Data = q.Data[:len(q.Data)-1]
			return pass(q)
		},
		"nothing": func(server.Request, passing) ([]byte, error) { return nil, nil },
		"twice": func(q server.Request, pass passing) ([]byte, error) {
			_, _ = pass(q)
			return pass(q)
		},
		"corrupted": func(q server.Request, pass passing) ([]byte, error) {
			q.Data = bytes.Clone(q.Data)
			q.Data[0] ^= 1
			return pass(q)
		},
	}
	for name, fault := range silent {
		for _, op := range changes {
			if !strings.Contains(op.name, "write") && !strings.Contains(op.name, "append") {
				continue
			}
			t.Run(name+"/"+op.name, func(t *testing.T) {
				withRelay(t, func(t *testing.T, r *relay) {
					if op.before != "-" {
						r.put(t, "target", op.before)
					}
					writes := 0
					r.set(func(_ int, q server.Request, pass passing) ([]byte, error) {
						if q.Group == adscodec.GroupFileWrite {
							if writes++; writes == 2 {
								return fault(q, pass)
							}
						}
						return pass(q)
					})
					rep, err := op.do(t.Context(), r.files)
					if name == "corrupted" && strings.Contains(op.name, "size only") {
						// What the documentation of VerifySizeOnly says.
						if err != nil || rep.Verification != client.VerificationSize || rep.Verified != 0 || r.content("target") == op.after {
							t.Errorf("%+v %v", rep, err)
						}
						return
					}
					if !errors.Is(err, client.ErrFileContent) || rep.Verification != client.VerificationNone || rep.Verified != 0 || rep.SHA256 != [32]byte{} || rep.Acknowledged != 10 {
						t.Errorf("%+v %v", rep, err)
					}
					check(t, r, op, 0, rep, err)
					if len(r.temporary()) != 0 {
						t.Error("the temporary file is left")
					}
				}, smallBlocks)
			})
		}
	}
}

// Something else holds the temporary name, or creates it at that moment.
func TestTemporaryFileOfOthers(t *testing.T) {
	withRelay(t, func(t *testing.T, r *relay) {
		var name string
		r.set(func(n int, q server.Request, pass passing) ([]byte, error) {
			if n == 1 {
				name = string(q.Data)
				r.put(t, name, "theirs")
			}
			return pass(q)
		})
		rep, err := r.files.WriteFile(t.Context(), "target", strings.NewReader("x"), client.WriteOptions{})
		if !errors.Is(err, client.ErrFileExists) || r.content(name) != "theirs" || rep.Temporary != "" || len(name) != len("ads-.tmp")+32 {
			t.Errorf("%q %+v %v", name, rep, err)
		}
	})
}

// The context of the caller ends in the middle: the file is closed, and the
// temporary file is deleted all the same.
func TestFileContext(t *testing.T) {
	withRelay(t, func(t *testing.T, r *relay) {
		ctx, cancel := context.WithCancel(t.Context())
		r.set(func(_ int, q server.Request, pass passing) ([]byte, error) {
			b, err := pass(q)
			if q.Group == adscodec.GroupFileWrite {
				cancel()
				time.Sleep(time.Millisecond)
			}
			return b, err
		})
		rep, err := r.files.WriteFile(ctx, "target", strings.NewReader(newContent), client.WriteOptions{})
		if !errors.Is(err, context.Canceled) || !errors.Is(err, client.ErrOutcomeUnknown) || rep.Sent != 4 || rep.Acknowledged != 0 ||
			rep.Temporary != "" || rep.Target != client.FileUnchanged || len(r.temporary()) != 0 {
			t.Errorf("%+v %v", rep, err)
		}
	}, smallBlocks)
}

// The context ends right before the rename, which is not sent then.
func TestFileContextBeforeRename(t *testing.T) {
	withRelay(t, func(t *testing.T, r *relay) {
		ctx, cancel := context.WithCancel(t.Context())
		closed := 0
		r.set(func(_ int, q server.Request, pass passing) ([]byte, error) {
			if q.Group == adscodec.GroupFileClose {
				if closed++; closed == 2 {
					cancel()
				}
			}
			return pass(q)
		})
		r.put(t, "target", "old")
		rep, err := r.files.WriteFile(ctx, "target", strings.NewReader(newContent), client.WriteOptions{Overwrite: true})
		if !errors.Is(err, context.Canceled) || !errors.Is(err, client.ErrNotSent) || rep.Verified != 10 || rep.Temporary != "" ||
			rep.Target != client.FileUnchanged || len(r.temporary()) != 0 || r.content("target") != "old" {
			t.Errorf("%+v %v", rep, err)
		}
	})
}

func TestReadFileFaults(t *testing.T) {
	ctx := context.Background()
	withRelay(t, func(t *testing.T, r *relay) {
		read := func(o client.ReadOptions) (string, error) {
			var b bytes.Buffer
			_, err := r.files.ReadFile(ctx, "a", &b, o)
			return b.String(), err
		}
		if _, err := read(client.ReadOptions{}); !errors.Is(err, adscodec.CodeNotFound) {
			t.Error(err)
		}
		if _, err := read(client.ReadOptions{AllowGrowing: true}); !errors.Is(err, adscodec.CodeNotFound) {
			t.Error(err)
		}
		grow := func(_ int, q server.Request, pass passing) ([]byte, error) {
			b, err := pass(q)
			if q.Group == adscodec.GroupFileRead && len(b) > 0 && len(r.content("a")) < 9 {
				r.put(t, "a", r.content("a")+"+")
			}
			return b, err
		}
		r.put(t, "a", "12345678")
		r.set(grow)
		if s, err := read(client.ReadOptions{}); !errors.Is(err, client.ErrFileChanged) || s != "12345678+" {
			t.Errorf("%q %v", s, err)
		}
		r.put(t, "a", "12345678")
		if s, err := read(client.ReadOptions{AllowGrowing: true}); err != nil || s != "12345678+" {
			t.Errorf("%q %v", s, err)
		}
		// The file goes away before the second lookup.
		r.set(func(_ int, q server.Request, pass passing) ([]byte, error) {
			b, err := pass(q)
			if q.Group == adscodec.GroupFileClose {
				_ = os.Remove(filepath.Join(r.dir, "a"))
			}
			return b, err
		})
		if _, err := read(client.ReadOptions{}); !errors.Is(err, adscodec.CodeNotFound) {
			t.Error(err)
		}
		// Short answers are not the end, and a failed close is reported.
		r.put(t, "a", "12345678")
		r.set(func(_ int, q server.Request, pass passing) ([]byte, error) {
			q.ReadLength = min(q.ReadLength, 324)
			if q.Group == adscodec.GroupFileRead {
				q.ReadLength = 1
			}
			b, err := pass(q)
			if q.Group == adscodec.GroupFileClose {
				err = adscodec.CodeDeviceError
			}
			return b, err
		})
		if s, err := read(client.ReadOptions{}); s != "12345678" || !errors.Is(err, client.ErrFileOpen) {
			t.Errorf("%q %v", s, err)
		}
	}, smallBlocks)
}

// A file and a listing without an end, and answers that make no sense.
func TestFilesHostile(t *testing.T) {
	entry := func(name string) []byte {
		b, err := adscodec.FileEntry{Handle: 300, Size: 4, Name: []byte(name)}.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	answer := func(group uint32, b []byte) func(int, server.Request, passing) ([]byte, error) {
		return func(_ int, q server.Request, pass passing) ([]byte, error) {
			if q.Group == group {
				return b, nil
			}
			return pass(q)
		}
	}
	withRelay(t, func(t *testing.T, r *relay) {
		ctx, f := t.Context(), r.files
		r.put(t, "a", "1234")
		r.set(answer(adscodec.GroupFileRead, []byte("1234")))
		if n, err := f.ReadFile(ctx, "a", io.Discard, client.ReadOptions{AllowGrowing: true}); !errors.Is(err, client.ErrLimit) || n != 100 {
			t.Error(n, err)
		}
		if rep, err := f.WriteFile(ctx, "b", strings.NewReader("1234"), client.WriteOptions{}); !errors.Is(err, client.ErrFileContent) || rep.Temporary != "" {
			t.Errorf("%+v %v", rep, err)
		}
		r.set(answer(adscodec.GroupFileFind, entry("a")))
		if _, err := f.List(ctx, "*"); !errors.Is(err, client.ErrLimit) || !errors.Is(err, client.ErrSearchOpen) {
			t.Error(err)
		}
		r.set(func(n int, q server.Request, _ passing) ([]byte, error) {
			if n < 2 {
				return entry("a"), nil
			}
			return nil, adscodec.CodeNotFound
		})
		if _, err := f.Stat(ctx, "a"); !errors.Is(err, client.ErrInvalidAnswer) {
			t.Error("two entries:", err)
		}
		r.set(func(n int, q server.Request, _ passing) ([]byte, error) {
			if n < 2 {
				return entry([]string{".", ".."}[n]), nil
			}
			return nil, adscodec.CodeNotFound
		})
		if e, err := f.List(ctx, "*"); err != nil || len(e) != 0 {
			t.Error(e, err)
		}
		for _, b := range [][]byte{nil, entry("a")[:100], entry(`..\a`), entry("a/b")} {
			r.set(answer(adscodec.GroupFileFind, b))
			if _, err := f.List(ctx, "*"); !errors.Is(err, client.ErrInvalidAnswer) || !errors.Is(err, client.ErrSearchOpen) {
				t.Error(err)
			}
		}
		r.set(func(n int, _ server.Request, _ passing) ([]byte, error) {
			if n == 0 {
				return entry("a"), nil
			}
			return nil, adscodec.CodeDeviceError
		})
		if _, err := f.List(ctx, "*"); !errors.Is(err, adscodec.CodeDeviceError) || !errors.Is(err, client.ErrSearchOpen) {
			t.Error(err)
		}
		r.set(answer(adscodec.GroupFileOpen, []byte{1}))
		rep, err := f.WriteFile(ctx, "b", strings.NewReader("1234"), client.WriteOptions{})
		if !errors.Is(err, client.ErrFileOpen) || rep.Temporary == "" || rep.Target != client.FileUnchanged || !strings.Contains(err.Error(), rep.Temporary) {
			t.Errorf("%+v %v", rep, err)
		}
		r.set(answer(adscodec.GroupFileFind, entry("a")[:324]))
		b := entry("a")
		copy(b[32:40], bytes.Repeat([]byte{0xFF}, 8)) // a size beyond any limit
		r.set(func(n int, _ server.Request, _ passing) ([]byte, error) {
			if n == 0 {
				return b, nil
			}
			return nil, adscodec.CodeNotFound
		})
		if _, err := f.AppendFile(ctx, "a", strings.NewReader("x"), client.AppendOptions{}); !errors.Is(err, client.ErrLimit) {
			t.Error(err)
		}
	}, client.WithLimits(client.Limits{FileBlock: 4, FileBytes: 100, FileEntries: 50}))
}

// A device that sees its file change between the requests of an append.
func TestAppendTogether(t *testing.T) {
	withRelay(t, func(t *testing.T, r *relay) {
		r.put(t, "a", "old")
		r.set(func(_ int, q server.Request, pass passing) ([]byte, error) {
			b, err := pass(q)
			if q.Group == adscodec.GroupFileClose && len(r.content("a")) == 6 {
				r.put(t, "a", r.content("a")+"!")
			}
			return b, err
		})
		rep, err := r.files.AppendFile(t.Context(), "a", strings.NewReader("new"), client.AppendOptions{})
		if !errors.Is(err, client.ErrFileContent) || rep.Target != client.FileChanged || r.content("a") != "oldnew!" {
			t.Errorf("%+v %v", rep, err)
		}
	})
}

type pattern struct{ n, size int64 }

func (p *pattern) Read(b []byte) (int, error) {
	b = b[:min(int64(len(b)), p.size-p.n)]
	if len(b) == 0 {
		return 0, io.EOF
	}
	for i := range b {
		b[i] = byte(p.n >> (8 * (p.n % 4)))
		p.n++
	}
	return len(b), nil
}

// A file of 64 MiB is written, verified, read and added to without holding more
// than a few blocks.
func TestLargeFileMemory(t *testing.T) {
	const most = 16 << 20
	size := int64(64 << 20)
	if measure.Race { // half as much, which is still twice what may be in use
		size = 32 << 20
	}
	heap := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	withRelay(t, func(t *testing.T, r *relay) {
		base := heap()
		r.set(func(n int, q server.Request, pass passing) ([]byte, error) {
			if n%256 == 255 {
				if h := heap() - base; h > most {
					t.Errorf("request %d: %d bytes", n, h)
				}
			}
			return pass(q)
		})
		want := sha256.New()
		_, _ = io.Copy(want, &pattern{size: size})
		rep, err := r.files.WriteFile(t.Context(), "big", &pattern{size: size}, client.WriteOptions{})
		if err != nil || rep.Verified != size || !bytes.Equal(rep.SHA256[:], want.Sum(nil)) {
			t.Fatalf("%+v %v", rep, err)
		}
		if rep, err = r.files.AppendFile(t.Context(), "big", strings.NewReader("end"), client.AppendOptions{}); err != nil || rep.Verified != 3 {
			t.Fatalf("%+v %v", rep, err)
		}
		_, _ = io.WriteString(want, "end")
		got := sha256.New()
		if n, err := r.files.ReadFile(t.Context(), "big", got, client.ReadOptions{}); err != nil || n != size+3 || !bytes.Equal(got.Sum(nil), want.Sum(nil)) {
			t.Fatal(n, err)
		}
	}, client.WithLimits(client.Limits{Memory: 1 << 20}))
}

func TestSystemService(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := server.New(serviceAddr(plcAddr.NetID), server.WithRoute(gatewayID, netip.MustParseAddr("192.0.2.20")))
		if err != nil {
			t.Fatal(err)
		}
		ln := pipe.Listen("192.0.2.10:48898")
		go func() { _ = s.Serve(ln) }()
		defer func() { _ = s.Close(); <-s.Done() }()
		c, err := client.Dial(t.Context(), "plc", client.WithDialer(ln.Dialer("192.0.2.20:5000")))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close(); <-c.Done() }()
		y := c.SystemService(plcAddr.NetID)
		if y.Device().Addr() != serviceAddr(plcAddr.NetID) {
			t.Error(y.Device().Addr())
		}
		if _, err := y.State(t.Context()); err == nil {
			t.Error("state without a handler")
		}
		if _, err := y.TargetDescription(t.Context()); err == nil {
			t.Error("description without a handler")
		}
		want := adscodec.SystemState{DeviceState: adscodec.DeviceState{ADS: adscodec.StateRun}, RestartIndex: 3, Build: 4024}
		length := 16
		_ = s.HandleRead(adscodec.GroupSystemState, func(context.Context, server.Request) ([]byte, error) { return want.Append(nil)[:length], nil })
		_ = s.HandleRead(adscodec.GroupTargetDescription, func(_ context.Context, r server.Request) ([]byte, error) {
			if r.Offset != 1 {
				return nil, adscodec.CodeInvalidIndexOffset
			}
			return []byte("<TcTargetDesc/>\x00\x00"), nil
		})
		if got, err := y.State(t.Context()); err != nil || got != want {
			t.Error(got, err)
		}
		length = 4
		if _, err := y.State(t.Context()); !errors.Is(err, client.ErrInvalidAnswer) {
			t.Error(err)
		}
		if got, err := y.TargetDescription(t.Context()); err != nil || got != "<TcTargetDesc/>" {
			t.Error(got, err)
		}
		var modes []uint32
		_ = s.HandleChange(adscodec.GroupFileFind, func(_ context.Context, r server.Request) ([]byte, error) {
			modes = append(modes, r.Offset)
			return nil, adscodec.CodeNotFound
		})
		_, _ = y.Files().List(t.Context(), "*")
		_, _ = y.BootFiles().List(t.Context(), "*")
		if len(modes) != 2 || modes[0] != 1 || modes[1] != 4 {
			t.Error(modes)
		}
	})
}

func TestFileWords(t *testing.T) {
	if s := fmt.Sprint(client.FileUnchanged, client.FileChanged, client.FileUnknown, client.VerificationNone, client.VerificationSize, client.VerificationSHA256); s != "unchanged changed unknown none size sha256" {
		t.Error(s)
	}
	if _, err := client.Dial(t.Context(), "x", client.WithLimits(client.Limits{FileBytes: math.MinInt})); err == nil {
		t.Error("a negative limit")
	}
}

// A device ends a list with 0x70C, and answers a list of a directory that is not
// there with the same code. The client asks for the directory itself then, as
// AdsLib does, so that a missing directory is an error and an empty one is not
// (the case store.list-nothing of ads-interop).
func TestListMissingDirectory(t *testing.T) {
	withRelay(t, func(t *testing.T, r *relay) {
		ctx, f := t.Context(), r.files
		for _, dir := range []string{"empty", "full"} {
			if err := os.Mkdir(filepath.Join(r.dir, dir), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		r.put(t, "full/b.bin", "x")
		list := func(pattern string) (string, []string, error) {
			r.set(nil)
			entries, err := f.List(ctx, pattern)
			var names, sent []string
			for _, e := range entries {
				names = append(names, string(e.Name))
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			return strings.Join(names, " "), append(sent, r.paths...), err
		}
		for _, c := range []struct {
			pattern, want string
			missing       bool
			sent          string // the paths of the requests that began a list
		}{
			{`full/*`, "b.bin", false, "full/*"},
			{`empty/*`, "", false, "empty/* empty"},
			{`empty\*.txt`, "", false, `empty\*.txt empty`},
			{`empty//?`, "", false, "empty//? empty"},
			{`nothing/*`, "", true, "nothing/* nothing"},
			{`full/nothing/*`, "", true, "full/nothing/* full/nothing"},
			// Nothing to look up: no directory, a plain path, the root, a drive, a wildcard in the directory.
			{`*.nothing`, "", false, "*.nothing"},
			{`nothing/x`, "", false, "nothing/x"},
			{`/*.nothing`, "", false, "/*.nothing"},
			{`*/x.*`, "", false, "*/x.*"},
		} {
			got, sent, err := list(c.pattern)
			if got != c.want || errors.Is(err, adscodec.CodeNotFound) != c.missing || err != nil && !c.missing || strings.Join(sent, " ") != c.sent {
				t.Errorf("%q: %q, %v, sent %q", c.pattern, got, err, sent)
			}
		}
		// What the look-up fails with is the error.
		r.set(func(n int, q server.Request, pass passing) ([]byte, error) {
			if n == 1 {
				return nil, adscodec.CodeDeviceError
			}
			return pass(q)
		})
		if got, err := f.List(ctx, "nothing/*"); !errors.Is(err, adscodec.CodeDeviceError) || errors.Is(err, adscodec.CodeNotFound) || got != nil {
			t.Error(got, err)
		}
	})
}

// The test server of ads-rs has no search of files and answers 0x702. A read needs the
// search only for its comparison, so it goes on without; what changes a file does not.
func TestReadFileWithoutSearch(t *testing.T) {
	for _, refusal := range []adscodec.ReturnCode{adscodec.CodeInvalidIndexGroup, adscodec.CodeServiceNotSupported} {
		withRelay(t, func(t *testing.T, r *relay) {
			ctx, f := t.Context(), r.files
			r.put(t, "a.txt", "content")
			noSearch := func(_ int, q server.Request, pass passing) ([]byte, error) {
				if q.Group == adscodec.GroupFileFind {
					return nil, refusal
				}
				return pass(q)
			}
			r.set(noSearch)
			var b bytes.Buffer
			n, err := f.ReadFile(ctx, "a.txt", &b, client.ReadOptions{})
			want := []uint32{adscodec.GroupFileFind, adscodec.GroupFileOpen, adscodec.GroupFileRead, adscodec.GroupFileRead, adscodec.GroupFileClose}
			if err != nil || n != 7 || b.String() != "content" || !slices.Equal(r.trace, want) {
				t.Errorf("%d %q %v, requests %v", n, b.String(), err, r.trace)
			}
			r.set(noSearch)
			if _, err = f.ReadFile(ctx, "nothing", &b, client.ReadOptions{}); !errors.Is(err, adscodec.CodeNotFound) {
				t.Error(err)
			}
			for name, change := range map[string]func() error{
				"write": func() error {
					_, err := f.WriteFile(ctx, "a.txt", strings.NewReader("x"), client.WriteOptions{Overwrite: true})
					return err
				},
				"append": func() error {
					_, err := f.AppendFile(ctx, "a.txt", strings.NewReader("x"), client.AppendOptions{})
					return err
				},
				"delete": func() error { return f.DeleteFile(ctx, "a.txt") },
			} {
				r.set(noSearch)
				if err := change(); !errors.Is(err, refusal) || !slices.Equal(r.trace, want[:1]) || r.content("a.txt") != "content" {
					t.Errorf("%s: %v, requests %v", name, err, r.trace)
				}
			}
			// Any other error of the search ends the read.
			r.set(func(_ int, q server.Request, pass passing) ([]byte, error) {
				return nil, adscodec.CodeDeviceError
			})
			if _, err = f.ReadFile(ctx, "a.txt", &b, client.ReadOptions{}); err == nil || len(r.trace) != 1 {
				t.Error(err, r.trace)
			}
		})
	}
}
