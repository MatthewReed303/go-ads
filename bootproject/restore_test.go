// SPDX-License-Identifier: MIT

package bootproject

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/leakcheck"
	"github.com/otfabric/go-ads/server"
)

// rig is a system service with a boot directory on this machine.
type rig struct {
	t      *testing.T
	s      *server.Server
	c      *client.SystemService
	dir    string
	starts atomic.Uint32 // 0: the device has no such state
	// before is called before each request. An error from it ends the connection.
	before func(b []byte) error
}

var errAnswerLost = errors.New("the answer is lost")

// wire calls rig.before before each write of the client.
type wire struct {
	net.Conn
	r    *rig
	lost *atomic.Bool
}

func (w wire) Write(b []byte) (int, error) {
	if w.r.before != nil {
		if err := w.r.before(b); errors.Is(err, errAnswerLost) {
			w.lost.Store(true)
		} else if err != nil {
			_ = w.Close()
			return 0, err
		}
	}
	return w.Conn.Write(b)
}

func (w wire) Read(b []byte) (int, error) {
	n, err := w.Conn.Read(b)
	if w.lost.Load() {
		_ = w.Close()
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

// project is a boot directory for most tests.
var project = map[string]string{"CurrentConfig.xml": "<x/>", "Plc/Port_851.app": "program", "Plc/Port_851.bootdata": "data", "Plc/empty": ""}

func connect(t *testing.T, files map[string]string) *rig {
	t.Helper()
	leakcheck.Check(t)
	root := t.TempDir()
	r := &rig{t: t, dir: filepath.Join(root, "Boot")}
	r.starts.Store(1)
	if err := os.Mkdir(r.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for p, s := range files {
		r.put(p, s)
	}
	f, err := server.OpenFiles(root, server.FileOptions{Write: true, Delete: true, Boot: "Boot"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	own := ams.Addr{NetID: ams.NetID{192, 0, 2, 20, 1, 1}, Port: 33000}
	r.s, err = server.New(ams.Addr{NetID: netID, Port: adscodec.PortSystemService}, server.WithRoute(own.NetID, netip.MustParseAddr("127.0.0.1")), server.WithInfo(adscodec.DeviceInfo{Name: "PLC", Major: 3, Minor: 1, Build: 4024}))
	if err != nil {
		t.Fatal(err)
	}
	r.state(adscodec.StateConfig)
	if err := errors.Join(r.s.ServeFiles(f), r.s.HandleRead(adscodec.GroupSystemState, func(context.Context, server.Request) ([]byte, error) {
		n := r.starts.Load()
		if n == 0 {
			return nil, adscodec.CodeInvalidIndexGroup
		}
		return adscodec.SystemState{DeviceState: r.s.State(), RestartIndex: uint16(n - 1)}.Append(nil), nil
	})); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.s.Close(); <-r.s.Done() })
	go func() { _ = r.s.Serve(ln) }()
	c, err := client.Dial(t.Context(), ln.Addr().String(), client.WithLocalAddr(own), client.WithDialer(func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := new(net.Dialer).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return wire{c, r, new(atomic.Bool)}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(); <-c.Done() })
	r.c = c.SystemService(netID)
	r.starts.Store(2)
	return r
}

func (r *rig) state(s adscodec.State) { r.s.SetState(adscodec.DeviceState{ADS: s}) }

func (r *rig) put(p, content string) {
	r.t.Helper()
	p = filepath.Join(r.dir, filepath.FromSlash(p))
	if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(content), 0o644)); err != nil {
		r.t.Fatal(err)
	}
}

// has returns the files that the device has.
func (r *rig) has() map[string]string {
	r.t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(r.dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(r.dir, p)
		out[filepath.ToSlash(rel)] = string(b)
		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *rig) holds(want map[string]string) {
	r.t.Helper()
	if got := r.has(); !maps.Equal(got, want) {
		r.t.Errorf("the device has %q, want %q", got, want)
	}
}

func (r *rig) backup(o Options) *Archive {
	r.t.Helper()
	a, err := Backup(r.t.Context(), r.c, o)
	if err != nil {
		r.t.Fatal(err)
	}
	return a
}

// on calls f before the nth request for an index group, once.
func (r *rig) on(group uint32, nth int, f func()) {
	n := 0
	r.before = func(b []byte) error {
		if asks(b, group) {
			if n++; n == nth {
				f()
			}
		}
		return nil
	}
}

func asks(b []byte, group uint32) bool {
	return len(b) >= 36 && uint32(b[32])|uint32(b[33])<<8|uint32(b[34])<<16|uint32(b[35])<<24 == group
}

func paths(files []File) (out []string) {
	for _, f := range files {
		out = append(out, f.Path)
	}
	return out
}

func statuses(d []Difference) map[string]Status {
	out := map[string]Status{}
	for _, x := range d {
		out[x.Path] = x.Status
	}
	return out
}

func TestBackup(t *testing.T) {
	r := connect(t, project)
	a := r.backup(Options{By: "test"})
	if !a.Complete() || a.Device != (Device{netID, "PLC", "3.1.4024"}) || a.Taken.By != "test" || !reflect.DeepEqual(a.Directories, []string{"Plc"}) {
		t.Errorf("%+v", a)
	}
	if got := paths(a.Files); !slices.Equal(got, slices.Sorted(maps.Keys(project))) {
		t.Error(got)
	}
	for _, f := range a.Files {
		if string(f.Data) != project[f.Path] || f.Modified.IsZero() {
			t.Errorf("%+v", f)
		}
	}
	if _, err := read(written(t, a)); err != nil {
		t.Error(err)
	}
	a = r.backup(Options{Except: []string{`plc\PORT_851.app`}})
	if a.Complete() || a.Files[1].Missing != "left out" || a.Files[1].Data != nil {
		t.Errorf("%+v", a.Files)
	}
	if _, err := Backup(t.Context(), r.c, Options{Except: []string{"nothing"}}); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	r.holds(project)
}

// What changes during a backup is named, and so is what cannot be read.
func TestBackupChanges(t *testing.T) {
	r := connect(t, map[string]string{"a": "1", "b": "2", "old/x": "3", "bad;\u00e9": "4"})
	opened := 0
	r.before = func(b []byte) error {
		if asks(b, adscodec.GroupFileOpen) {
			if opened++; opened == 1 {
				r.put("a", "longer")
				r.put("b", "longer")
				r.put("new/y", "")
				if err := os.RemoveAll(filepath.Join(r.dir, "old")); err != nil {
					t.Error(err)
				}
			}
		}
		return nil
	}
	a := r.backup(Options{})
	if want := []string{"a: changed", "b: changed", "new/y: new", "new: new", "old/x: gone", "old: gone"}; !slices.Equal(a.Taken.Changed, want) {
		t.Errorf("%q", a.Taken.Changed)
	}
	missing := 0
	for _, f := range a.Files {
		if f.Missing != "" {
			missing++
		}
	}
	if a.Complete() || missing < 2 { // the bad name, and one or more of the others
		t.Errorf("%+v", a.Files)
	}
	again, err := read(written(t, a))
	if err != nil {
		t.Fatal(err)
	}
	// The name that no request can have is left out by what the archive calls it.
	if got := again.Files[slices.IndexFunc(again.Files, func(f File) bool { return strings.HasPrefix(f.Path, "bad") })].Path; !strings.Contains(got, `\`) {
		t.Error(got)
	} else if out, err := leftOut([]string{got}, []string{fold(got)}); err != nil || !out[fold(got)] {
		t.Error(err)
	}
}

func TestWalkRefused(t *testing.T) {
	one := []byte("a")
	for name, tt := range map[string]struct {
		answer func(n int) ([]byte, error)
		want   error
	}{
		"twice": {func(n int) ([]byte, error) { return adscodec.FileEntry{Handle: 1, Name: one}.Append(nil) }, nil},
		"dir again": {func(n int) ([]byte, error) {
			return adscodec.FileEntry{Handle: 1, Name: one, Attributes: adscodec.FileAttributes(n == 0, false)}.Append(nil)
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := connect(t, nil)
			if err := r.s.ServeFiles(nil); err != nil {
				t.Fatal(err)
			}
			n := 0
			find := func(_ context.Context, q server.Request) ([]byte, error) {
				if string(q.Data) == "a" { // the directory itself: asked for when nothing is in it
					return adscodec.FileEntry{Handle: 2, Name: one, Attributes: adscodec.FileAttributes(true, false)}.Append(nil)
				}
				if len(q.Data) > 1 || n == 2 || q.Offset == 2 { // below a directory, or at the end
					return nil, adscodec.CodeNotFound
				}
				n++
				return tt.answer(n - 1)
			}
			if err := r.s.HandleChange(adscodec.GroupFileFind, find); err != nil {
				t.Fatal(err)
			}
			tr, err := walk(t.Context(), r.c.BootFiles())
			if err != nil || len(tr.files)+len(tr.dirs) != 3 {
				t.Errorf("%+v, %v", tr, err)
			}
		})
	}
}

func TestWalkLimit(t *testing.T) {
	r := connect(t, nil)
	if err := r.s.ServeFiles(nil); err != nil {
		t.Fatal(err)
	}
	n := 0
	if err := r.s.HandleChange(adscodec.GroupFileFind, func(_ context.Context, q server.Request) ([]byte, error) {
		if n++; n%5000 == 0 {
			return nil, adscodec.CodeNotFound
		}
		// Each directory has another one, and many files.
		return adscodec.FileEntry{Handle: 1, Name: fmt.Append(nil, n), Attributes: adscodec.FileAttributes(n%5000 == 1, false)}.Append(nil)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Backup(t.Context(), r.c, Options{}); !errors.Is(err, ErrLimit) || !strings.Contains(err.Error(), "directories") {
		t.Error(err)
	}
}

// Without an answer there is no archive and no plan.
func TestCutReading(t *testing.T) {
	saved := archive()
	t.Run("canceled", func(t *testing.T) {
		r := connect(t, project)
		saved = r.backup(Options{})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := Backup(ctx, r.c, Options{}); !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	for name, f := range map[string]func(*rig) error{
		"backup":   func(r *rig) error { _, err := Backup(r.t.Context(), r.c, Options{}); return err },
		"validate": func(r *rig) error { _, err := saved.Validate(r.t.Context(), r.c, nil); return err },
	} {
		t.Run(name, func(t *testing.T) {
			for at, cut := 1, true; cut; at++ {
				cut = false
				if !t.Run("", func(t *testing.T) {
					r := connect(t, project)
					n := 0
					r.before = func([]byte) error {
						if n++; n == at {
							cut = true
							return io.ErrClosedPipe
						}
						return nil
					}
					if err := f(r); (err != nil) != cut {
						t.Errorf("request %d: %v", at, err)
					}
				}) {
					return
				}
			}
		})
	}
}

func TestValidate(t *testing.T) {
	r := connect(t, project)
	a := archive(
		file("CurrentConfig.xml", "<y/>"), file("Plc/Port_851.app", "programs"), file("Plc/Port_851.bootdata", "data"), file("Plc/new", ""),
		File{Path: "Plc/unknown", Missing: "busy"}, file("Plc/skip", "x"), file("Other/x", "x"), file("dir", "x"), file("CurrentConfig.xml.d/x", ""))
	a.Directories = []string{"Plc", "Other", "CurrentConfig.xml.d"}
	r.put("dir/x", "x")
	r.put("CurrentConfig.xml.d", "a file here")
	p, err := a.Validate(t.Context(), r.c, []string{"Plc/skip"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Status{
		"CurrentConfig.xml": Differs, "Plc/Port_851.app": Differs, "Plc/Port_851.bootdata": Same, "Plc/new": Missing, "Plc/unknown": NoContent, "Plc/skip": LeftOut,
		"Other/x": NoDirectory, "dir": OtherKind, "CurrentConfig.xml.d/x": OtherKind, "Plc/empty": OnlyThere, "dir/x": OnlyThere, "CurrentConfig.xml.d": OnlyThere,
	}
	if got := statuses(p.Files); !maps.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	if got := statuses(p.Problems()); len(got) != 4 || p.State.ADS != adscodec.StateConfig || p.Device.NetID != netID {
		t.Errorf("%v, %+v", got, p)
	}
	_, err = a.Restore(t.Context(), r.c, RestoreOptions{Backup: NoBackup})
	var bad *ProblemsError
	if !errors.As(err, &bad) || !errors.Is(err, ErrNotRestorable) || len(bad.Problems) != 4 || !strings.Contains(err.Error(), "CurrentConfig.xml.d/x") {
		t.Error(err)
	}
	if _, err := a.Validate(t.Context(), r.c, []string{"nothing"}); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	if _, err := archive(file("..", "")).Validate(t.Context(), r.c, nil); !errors.Is(err, ErrArchive) {
		t.Error(err)
	}
}

// A file that changes while it is compared.
func TestValidateChanges(t *testing.T) {
	for name, tt := range map[string]struct {
		change func(r *rig)
		want   Status
	}{
		"more":  {func(r *rig) { r.put("a", "123456") }, Differs},
		"other": {func(r *rig) { r.put("a", "0") }, Unreadable},
	} {
		t.Run(name, func(t *testing.T) {
			r := connect(t, map[string]string{"a": "123"})
			a := r.backup(Options{})
			r.on(adscodec.GroupFileOpen, 1, func() { tt.change(r) })
			if p, err := a.Validate(t.Context(), r.c, nil); err != nil || p.Files[0].Status != tt.want {
				t.Errorf("%+v, %v", p, err)
			}
		})
	}
}

// changed is project after somebody worked on it.
func (r *rig) work() {
	r.put("Plc/Port_851.app", "another program")
	r.put("Plc/later", "stays")
	if err := os.Remove(filepath.Join(r.dir, "Plc", "Port_851.bootdata")); err != nil {
		r.t.Fatal(err)
	}
}

func after() map[string]string {
	m := maps.Clone(project)
	m["Plc/later"] = "stays"
	return m
}

func TestRestore(t *testing.T) {
	r := connect(t, project)
	saved := r.backup(Options{})
	r.work()
	before := r.has()
	var kept *Archive
	res, err := saved.Restore(t.Context(), r.c, RestoreOptions{Backup: func(_ context.Context, a *Archive) error {
		kept = a
		r.holds(before)
		return nil
	}})
	if err != nil || !res.Complete() {
		t.Fatalf("%+v, %v", res, err)
	}
	if want := []Write{{Path: "Plc/Port_851.app", Outcome: Written}, {Path: "Plc/Port_851.bootdata", Outcome: Written}}; !reflect.DeepEqual(res.Writes, want) {
		t.Errorf("%+v", res.Writes)
	}
	r.holds(after()) // nothing is deleted

	// What was replaced is an archive like any other, and brings the old program back.
	kept, err = read(written(t, kept))
	if err != nil || !slices.Equal(paths(kept.Files), []string{"Plc/Port_851.app"}) || !kept.Complete() {
		t.Fatalf("%+v, %v", kept, err)
	}
	if res, err = kept.Restore(t.Context(), r.c, RestoreOptions{Backup: NoBackup}); err != nil || !res.Complete() || r.has()["Plc/Port_851.app"] != "another program" {
		t.Errorf("%+v, %v", res, err)
	}

	// With nothing to do, nothing is asked to be kept.
	res, err = kept.Restore(t.Context(), r.c, RestoreOptions{Backup: func(context.Context, *Archive) error { t.Error("called"); return nil }})
	if err != nil || !res.Complete() || len(res.Writes) != 0 {
		t.Errorf("%+v, %v", res, err)
	}
}

// Without the consent for it, nothing is changed.
func TestRestoreRefused(t *testing.T) {
	failed := errors.New("disk full")
	for name, tt := range map[string]struct {
		change func(r *rig, a *Archive, o *RestoreOptions)
		want   error
		agree  func(o *RestoreOptions) // nil when there is no consent
	}{
		"no function": {func(_ *rig, _ *Archive, o *RestoreOptions) { o.Backup = nil }, ErrBackup, func(o *RestoreOptions) { o.Backup = NoBackup }},
		"backup fails": {func(_ *rig, _ *Archive, o *RestoreOptions) {
			o.Backup = func(context.Context, *Archive) error { return failed }
		}, failed, nil},
		"other device": {func(_ *rig, a *Archive, _ *RestoreOptions) { a.Device.NetID[0]++ }, ErrOtherDevice, func(o *RestoreOptions) { o.OtherDevice = true }},
		"Run":          {func(r *rig, _ *Archive, _ *RestoreOptions) { r.state(adscodec.StateRun) }, ErrState, func(o *RestoreOptions) { o.NotInConfig = true }},
		"no starts":    {func(r *rig, _ *Archive, _ *RestoreOptions) { r.starts.Store(1) }, ErrState, func(o *RestoreOptions) { o.UndetectedRestart = true }},
		"older device": {func(r *rig, _ *Archive, _ *RestoreOptions) { r.starts.Store(0) }, ErrState, func(o *RestoreOptions) { o.UndetectedRestart = true }},
		"not in it":    {func(_ *rig, a *Archive, _ *RestoreOptions) { a.Files[0] = File{Path: a.Files[0].Path, Missing: "busy"} }, ErrNotRestorable, func(o *RestoreOptions) { o.Except = []string{"CurrentConfig.xml"} }},
		"slip":         {func(_ *rig, _ *Archive, o *RestoreOptions) { o.Except = []string{"nothing"} }, ErrNotFound, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := connect(t, project)
			a := r.backup(Options{})
			r.work()
			before := r.has()
			o := RestoreOptions{Backup: NoBackup}
			tt.change(r, a, &o)
			if res, err := a.Restore(t.Context(), r.c, o); !errors.Is(err, tt.want) || res != nil {
				t.Errorf("%+v, %v", res, err)
			}
			r.holds(before)
			if tt.agree != nil {
				tt.agree(&o)
				if res, err := a.Restore(t.Context(), r.c, o); err != nil || !res.Complete() {
					t.Errorf("%+v, %v", res, err)
				}
				r.holds(after())
			}
		})
	}
}

// Something happens after the plan was made: before the backup, before the first file, or
// before the second one.
func TestRestoreMeanwhile(t *testing.T) {
	const app, data = "Plc/Port_851.app", "Plc/Port_851.bootdata"
	for name, tt := range map[string]struct {
		first bool // before the first file, and else before the second
		do    func(r *rig)
		want  error
	}{
		"changed":        {true, func(r *rig) { r.put(app, "a third") }, ErrChanged},
		"deleted":        {true, func(r *rig) { _ = os.Remove(filepath.Join(r.dir, "Plc", "Port_851.app")) }, adscodec.CodeNotFound},
		"state":          {true, func(r *rig) { r.state(adscodec.StateRun) }, ErrState},
		"started":        {true, func(r *rig) { r.starts.Add(1) }, ErrState},
		"no state":       {true, func(r *rig) { r.starts.Store(0) }, ErrState},
		"started, later": {false, func(r *rig) { r.starts.Add(1) }, ErrState},
		"appeared":       {false, func(r *rig) { r.put(data, "somebody's") }, client.ErrFileExists},
	} {
		t.Run(name, func(t *testing.T) {
			r := connect(t, project)
			a := r.backup(Options{})
			r.work()
			o := RestoreOptions{Backup: func(context.Context, *Archive) error {
				if tt.first {
					tt.do(r)
				} else {
					r.on(adscodec.GroupFileRename, 1, func() { tt.do(r) })
				}
				return nil
			}}
			res, err := a.Restore(t.Context(), r.c, o)
			if !errors.Is(err, tt.want) || (res == nil) != tt.first {
				t.Fatalf("%+v, %v", res, err)
			}
			if !tt.first {
				if res.Complete() || res.Writes[0].Outcome != Written || res.Writes[1].Outcome == Written || res.Writes[1].Err == nil {
					t.Errorf("%+v", res.Writes)
				}
			}
		})
	}
	t.Run("while it is kept", func(t *testing.T) {
		for name, tt := range map[string]struct {
			at     int // the listings of both directories are 1 to 4
			change func(r *rig)
		}{
			"changed before": {5, func(r *rig) { r.put(app, "a third") }},
			"changed":        {7, func(r *rig) { r.put(app, "a third") }},
			"deleted":        {7, func(r *rig) { _ = os.Remove(filepath.Join(r.dir, "Plc", "Port_851.app")) }},
		} {
			t.Run(name, func(t *testing.T) {
				r := connect(t, map[string]string{app: "program"})
				a := r.backup(Options{})
				r.put(app, "another program") // of another size, so that validating does not open it
				asked := 0
				r.before = func(b []byte) error {
					if asks(b, adscodec.GroupFileFind) {
						if asked++; asked == tt.at {
							tt.change(r)
						}
					}
					return nil
				}
				if res, err := a.Restore(t.Context(), r.c, RestoreOptions{Backup: NoBackup}); !errors.Is(err, ErrBackup) || res != nil {
					t.Errorf("%+v, %v", res, err)
				}
			})
		}
	})
	t.Run("after it was written", func(t *testing.T) {
		r := connect(t, project)
		a := r.backup(Options{})
		r.work()
		renamed := false
		r.before = func(b []byte) error {
			switch {
			case asks(b, adscodec.GroupFileRename):
				renamed = true
			case renamed && asks(b, adscodec.GroupFileFind):
				renamed = false
				r.put(app, "a fourth")
			}
			return nil
		}
		res, err := a.Restore(t.Context(), r.c, RestoreOptions{Backup: NoBackup})
		if !errors.Is(err, ErrChanged) || res == nil || res.Writes[0].Outcome != NotVerified || res.Writes[1].Outcome != NotSent {
			t.Errorf("%+v, %v", res, err)
		}
	})
}

// The connection ends at every request of a restore in turn. What the result says is what the
// device has.
func TestRestoreCut(t *testing.T) {
	for name, how := range map[string]error{"not sent": io.ErrClosedPipe, "answer lost": errAnswerLost} {
		t.Run(name, func(t *testing.T) {
			seen := map[Outcome]bool{}
			for at, cut := 1, true; cut; at++ {
				if !t.Run("", func(t *testing.T) { cut = restoreCut(t, at, how, seen) }) {
					return
				}
			}
			for _, o := range []Outcome{Written, NotVerified, NotWritten, NotSent, OutcomeUnknown} {
				if !seen[o] {
					t.Errorf("no file was %q", o)
				}
			}
		})
	}
}

// restoreCut ends the connection at a request of a restore, and reports whether there was
// one with that number.
func restoreCut(t *testing.T, at int, how error, seen map[Outcome]bool) (cut bool) {
	r := connect(t, project)
	a := r.backup(Options{})
	r.work()
	before, n := r.has(), 0
	r.before = func([]byte) error {
		if n++; n == at {
			cut = true
			return how
		}
		return nil
	}
	res, err := a.Restore(t.Context(), r.c, RestoreOptions{Backup: NoBackup})
	if res == nil {
		if !cut || err == nil {
			t.Fatalf("request %d: %v", at, err)
		}
		r.holds(before)
		return cut
	}
	if res.Complete() != (err == nil) {
		t.Errorf("request %d: complete: %t, %v", at, res.Complete(), err)
	}
	has := r.has()
	for _, w := range res.Writes {
		seen[w.Outcome] = true
		now, there := has[w.Path]
		old, was := before[w.Path]
		isOld, isNew := now == old && there == was, there && now == project[w.Path]
		switch {
		case !isOld && !isNew,
			(w.Outcome == Written || w.Outcome == NotVerified) && !isNew,
			(w.Outcome == NotSent || w.Outcome == NotWritten) && !isOld:
			t.Errorf("request %d: %+v, and the device has %q", at, w, now)
		}
		delete(has, w.Path)
		if w.Temporary != "" {
			delete(has, strings.ReplaceAll(w.Temporary, `\`, "/"))
		}
	}
	if want := map[string]string{"CurrentConfig.xml": "<x/>", "Plc/empty": "", "Plc/later": "stays"}; !maps.Equal(has, want) {
		t.Errorf("request %d: other files: %q", at, has)
	}
	return cut
}
