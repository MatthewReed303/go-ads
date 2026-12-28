// SPDX-License-Identifier: MIT

package bootproject

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
)

// Errors of a restore. Without a [Result], nothing on the device was changed.
var (
	// ErrNotRestorable reports files that cannot be restored: see [Plan.Problems].
	ErrNotRestorable = errors.New("bootproject: some files cannot be restored")
	// ErrOtherDevice reports an archive of another NetID.
	ErrOtherDevice = errors.New("bootproject: it is from another device")
	// ErrState reports a system in a state that the caller did not agree to, or that started
	// again.
	ErrState = errors.New("bootproject: TwinCAT is not in a state for a restore")
	// ErrBackup reports that there is no function for the files that are replaced, or that it
	// failed.
	ErrBackup = errors.New("bootproject: the files that would be replaced were not saved")
	// ErrChanged reports a file that something else changed during the restore.
	ErrChanged = errors.New("bootproject: the file is no longer the one that was compared")
)

// Plan is how an archive compares with a device.
type Plan struct {
	Device Device
	State  adscodec.DeviceState // of the system service
	// Files has every file of the archive and of the device, sorted by path. Old is what the
	// archive has, and New is what the device has now.
	Files []Difference

	now *tree
}

// Problems returns the files that stop a restore. The caller can leave each of them out.
func (p *Plan) Problems() []Difference {
	var out []Difference
	for _, d := range p.Files {
		switch d.Status {
		case NoContent, Unreadable, NoDirectory, OtherKind:
			out = append(out, d)
		}
	}
	return out
}

// ProblemsError has the files that stop a restore. It matches [ErrNotRestorable].
type ProblemsError struct{ Problems []Difference }

func (e *ProblemsError) Error() string {
	d := e.Problems[0]
	return fmt.Sprintf("%v: %d, the first is %q: %s", ErrNotRestorable, len(e.Problems), d.Path, cmp.Or(d.Detail, string(d.Status)))
}

// Unwrap returns [ErrNotRestorable].
func (e *ProblemsError) Unwrap() error { return ErrNotRestorable }

// Validate compares every file of the archive with the device, by content, and writes
// nothing. except has paths of files of the archive to leave out. One that it does not have
// is an error: it may be a slip of the pen.
func (a *Archive) Validate(ctx context.Context, s *client.SystemService, except []string) (*Plan, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	keys := make([]string, len(a.Files))
	for i, f := range a.Files {
		keys[i] = fold(f.Path)
	}
	out, err := leftOut(except, keys)
	if err != nil {
		return nil, err
	}
	p := &Plan{Device: device(ctx, s)}
	if p.State, _, err = state(ctx, s); err != nil {
		return nil, err
	}
	if p.now, err = walk(ctx, s.BootFiles()); err != nil {
		return nil, err
	}
	for i, f := range a.Files {
		d := Difference{Path: f.Path, Old: f.version()}
		e, there := p.now.files[keys[i]]
		if there {
			d.New = Version{int64(e.Size), e.Modified}
		}
		_, dir := p.now.dirs[keys[i]]
		_, parentDir := p.now.dirs[parent(keys[i])]
		_, parentFile := p.now.files[parent(keys[i])]
		switch {
		case out[keys[i]]:
			d.Status = LeftOut
		case f.Missing != "":
			d.Status, d.Detail = NoContent, f.Missing
		case dir || parentFile:
			d.Status = OtherKind
		case !parentDir:
			d.Status, d.Detail = NoDirectory, fmt.Sprintf("the device has no directory %q, and no request that makes one is published", parent(f.Path))
		case !there:
			d.Status = Missing
		default:
			if d.Status, err = compare(ctx, s, f, e); err != nil {
				if !ofFile(ctx, err) {
					return nil, err
				}
				d.Status, d.Detail = Unreadable, err.Error()
			}
		}
		p.Files = append(p.Files, d)
	}
	for k, e := range p.now.files {
		if !slices.Contains(keys, k) {
			p.Files = append(p.Files, Difference{Path: e.path, Status: OnlyThere, Detail: e.problem, New: Version{int64(e.Size), e.Modified}})
		}
	}
	sortByPath(p.Files)
	return p, nil
}

func compare(ctx context.Context, s *client.SystemService, f File, e entry) (Status, error) {
	if e.Size != uint64(len(f.Data)) {
		return Differs, nil
	}
	if ok, err := same(ctx, s.BootFiles(), e.path, f.Data); !ok || err != nil {
		return Differs, err
	}
	return Same, nil
}

// state reads the state of the system service, and what tells one start from another. ok is
// false when the device does not have that.
func state(ctx context.Context, s *client.SystemService) (now adscodec.DeviceState, start *adscodec.SystemState, err error) {
	full, err := s.State(ctx)
	switch {
	case err == nil && full.CountsStarts():
		return full.DeviceState, &full, nil
	case err == nil:
		return full.DeviceState, nil, nil
	case errors.Is(err, adscodec.CodeServiceNotSupported) || errors.Is(err, adscodec.CodeInvalidIndexGroup):
		now, err = s.Device().State(ctx)
	}
	return now, nil, err
}

// RestoreOptions has what a caller agrees to.
type RestoreOptions struct {
	// Except has paths of files to leave out: see [Archive.Validate].
	Except []string
	// Backup gets an archive of the files that are about to be replaced, after all checks and
	// before the first change. Files that the device does not have yet are not in it. There is
	// no undo: **that the archive lasts is the duty of the caller**, and go-ads does not look
	// at what the function does. An error from it ends the restore, with nothing changed. It is
	// not optional. [NoBackup] is for a caller that wants none.
	Backup func(ctx context.Context, before *Archive) error
	// OtherDevice allows an archive of another NetID.
	OtherDevice bool
	// NotInConfig allows a restore while TwinCAT is not in Config. It can then write its own
	// files, such as the persistent data when it stops, over those that were restored.
	NotInConfig bool
	// UndetectedRestart allows a device that does not tell about its starts. One in the middle
	// of a restore would then run with files of two projects.
	UndetectedRestart bool
}

// NoBackup is a [RestoreOptions].Backup that keeps nothing: what is replaced is lost.
func NoBackup(context.Context, *Archive) error { return nil }

// Outcome says what happened to one file.
type Outcome string

// The outcomes. Written says that the file has its name, and was read back before that and
// after.
const (
	Written        Outcome = "written"
	NotVerified    Outcome = "not verified" // it has its name, and was not read back after that
	NotWritten     Outcome = "not written"  // the file is as it was
	NotSent        Outcome = "not sent"     // because something before it went wrong
	OutcomeUnknown Outcome = "unknown"
)

// Write is what happened to one file that had to be written.
type Write struct {
	Path    string
	Outcome Outcome
	// Temporary is the path of a file that may be left on the device.
	Temporary string
	Err       error
}

// Result is what a restore did.
type Result struct {
	Plan   *Plan
	Writes []Write // in the order in which they were sent
}

// Complete reports whether every file that had to be written is written and was read back.
// Nothing else is a success: the directory then has files of two projects, and TwinCAT should
// not start before that is repaired.
func (r *Result) Complete() bool {
	return !slices.ContainsFunc(r.Writes, func(w Write) bool { return w.Outcome != Written })
}

// Restore writes the files of the archive that the device does not have, or has with other
// content. It validates the archive first, all of it, and changes nothing when one file cannot
// be restored and is not left out, or when the caller did not agree to something that
// [RestoreOptions] names.
//
// **It replaces the program that the device runs after its next start.** It never starts or
// stops TwinCAT, deletes no file, and makes no directory.
//
// It is not atomic. Each file is written to a temporary name, read back, renamed as
// [client.Files.WriteFile] does it, and read once more. Before each, the state of TwinCAT is
// read, and the file is looked at: when either is not as before, or anything else goes wrong,
// nothing more is sent. Nothing is sent twice.
//
// With an error and a result, the result says what happened to each file.
func (a *Archive) Restore(ctx context.Context, s *client.SystemService, o RestoreOptions) (*Result, error) {
	if o.Backup == nil {
		return nil, fmt.Errorf("%w: no function for them", ErrBackup)
	}
	if to := s.Device().Addr().NetID; a.Device.NetID != to && !o.OtherDevice {
		return nil, fmt.Errorf("%w: %s, and this is %s", ErrOtherDevice, a.Device.NetID, to)
	}
	w := writer{s: s, o: o}
	if err := w.first(ctx); err != nil {
		return nil, err
	}
	p, err := a.Validate(ctx, s, o.Except)
	if err != nil {
		return nil, err
	}
	if bad := p.Problems(); len(bad) > 0 {
		return nil, &ProblemsError{bad}
	}
	files := map[string]File{}
	for _, f := range a.Files {
		files[f.Path] = f
	}
	var todo []File
	left := int64(MaxBytes)
	before := &Archive{Device: p.Device, Taken: Taken{By: a.Taken.By, Begin: time.Now().UTC()}}
	for _, d := range p.Files {
		if d.Status != Differs && d.Status != Missing {
			continue
		}
		f := files[d.Path]
		todo = append(todo, f)
		if d.Status == Missing {
			continue
		}
		e := p.now.files[fold(d.Path)]
		old := File{Path: e.path, Modified: e.Modified}
		if old.Data, err = content(ctx, s.BootFiles(), e.path, left); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrBackup, err)
		}
		if uint64(len(old.Data)) != e.Size {
			return nil, fmt.Errorf("%w: %q: %w", ErrBackup, e.path, ErrChanged)
		}
		left -= int64(len(old.Data))
		old.SHA256 = sha256.Sum256(old.Data)
		before.Files = append(before.Files, old)
	}
	for k, d := range p.now.dirs {
		if k != "" {
			before.Directories = append(before.Directories, d)
		}
	}
	slices.Sort(before.Directories)
	before.Taken.End = time.Now().UTC()
	r := &Result{Plan: p}
	if len(todo) == 0 {
		return r, nil
	}
	if err := o.Backup(ctx, before); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBackup, err)
	}
	sent := false
	for i, f := range todo {
		x := Write{Path: f.Path}
		e, there := p.now.files[fold(f.Path)]
		if err = w.check(ctx, f.Path, e, there); err != nil {
			x.Outcome = NotSent
		} else {
			sent = true
			err = w.write(ctx, f, e, there, &x)
		}
		x.Err = err
		r.Writes = append(r.Writes, x)
		if err != nil {
			for _, f := range todo[i+1:] {
				r.Writes = append(r.Writes, Write{Path: f.Path, Outcome: NotSent})
			}
			break
		}
	}
	if !sent {
		return nil, err
	}
	return r, err
}

type writer struct {
	s     *client.SystemService
	o     RestoreOptions
	state adscodec.DeviceState
	start *adscodec.SystemState
}

func (w *writer) first(ctx context.Context) (err error) {
	if w.state, w.start, err = state(ctx, w.s); err != nil {
		return err
	}
	switch {
	case w.state.ADS != adscodec.StateConfig && !w.o.NotInConfig:
		return fmt.Errorf("%w: it is in %s and not in Config", ErrState, w.state.ADS)
	case w.start == nil && !w.o.UndetectedRestart:
		return fmt.Errorf("%w: the device does not tell about its starts", ErrState)
	}
	return nil
}

// check looks whether anything is another thing than when the plan was made.
func (w *writer) check(ctx context.Context, path string, e entry, there bool) error {
	now, start, err := state(ctx, w.s)
	switch {
	case err != nil:
		return err
	case now.ADS != w.state.ADS:
		return fmt.Errorf("%w: it was in %s and is in %s", ErrState, w.state.ADS, now.ADS)
	case w.start != nil && (start == nil || start.RestartedSince(*w.start)):
		return fmt.Errorf("%w: it started again", ErrState)
	case !there: // the device refuses to replace what appeared meanwhile
		return nil
	}
	x, err := w.s.BootFiles().Stat(ctx, native(e.path))
	if err == nil && (x.IsDir() || x.Size != e.Size || !x.Modified.Equal(e.Modified)) {
		err = fmt.Errorf("%w: %q", ErrChanged, path)
	}
	return err
}

func (w *writer) write(ctx context.Context, f File, e entry, there bool, x *Write) error {
	path := f.Path
	if there {
		path = e.path // as the device spells it
	}
	rep, err := w.s.BootFiles().WriteFile(ctx, native(path), bytes.NewReader(f.Data), client.WriteOptions{Overwrite: there})
	x.Temporary = rep.Temporary
	if err != nil {
		if x.Outcome = OutcomeUnknown; rep.Target == client.FileUnchanged {
			x.Outcome = NotWritten
		}
		return err
	}
	x.Outcome = NotVerified
	ok, err := same(ctx, w.s.BootFiles(), path, f.Data)
	if err == nil && !ok {
		err = fmt.Errorf("%w: %q after it was written", ErrChanged, path)
	}
	if err == nil {
		x.Outcome = Written
	}
	return err
}
