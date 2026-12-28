// SPDX-License-Identifier: MIT

package bootproject

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/client"
)

// Options says what [Backup] takes.
type Options struct {
	// Except has paths of files to leave out. They are in the archive without content, so
	// it is not complete.
	Except []string
	// By names the program that makes the archive.
	By string
}

// Backup reads the boot directory of a device, with all that is in it. It writes nothing.
//
// The files are read one after the other. One that changes meanwhile, or cannot be read, is in
// the archive with the reason and without content: see [Archive.Complete]. Without an answer
// from the device there is no archive.
func Backup(ctx context.Context, s *client.SystemService, o Options) (*Archive, error) {
	a := &Archive{Device: device(ctx, s), Taken: Taken{By: o.By, Begin: time.Now().UTC()}}
	t, err := walk(ctx, s.BootFiles())
	if err != nil {
		return nil, err
	}
	out, err := leftOut(o.Except, slices.Collect(maps.Keys(t.files)))
	if err != nil {
		return nil, err
	}
	left := int64(MaxBytes)
	for k, e := range t.files {
		f := File{Path: e.path, Modified: e.Modified, Missing: e.problem}
		switch {
		case out[k]:
			f.Missing = "left out"
		case f.Missing == "":
			if f.Data, err = content(ctx, s.BootFiles(), e.path, left); err != nil {
				if !ofFile(ctx, err) {
					return nil, err
				}
				f.Data, f.Missing = nil, err.Error()
				break
			}
			left -= int64(len(f.Data))
			f.SHA256 = sha256.Sum256(f.Data)
		}
		a.Files = append(a.Files, f)
	}
	slices.SortFunc(a.Files, func(x, y File) int { return cmp.Compare(x.Path, y.Path) })
	for _, d := range t.dirs {
		if d != "" {
			a.Directories = append(a.Directories, d)
		}
	}
	slices.Sort(a.Directories)
	again, err := walk(ctx, s.BootFiles())
	if err != nil {
		return nil, err
	}
	a.Taken.Changed, a.Taken.End = t.changes(again), time.Now().UTC()
	return a, nil
}

// device asks for the name and the version, which not every system service has.
func device(ctx context.Context, s *client.SystemService) Device {
	d := Device{NetID: s.Device().Addr().NetID}
	if i, err := s.Device().Info(ctx); err == nil {
		d.Name, d.Version = i.Name, fmt.Sprintf("%d.%d.%d", i.Major, i.Minor, i.Build)
	}
	return d
}

// ofFile reports whether an error is about one file, and not about the connection.
func ofFile(ctx context.Context, err error) bool {
	var code adscodec.ReturnCode
	switch {
	case ctx.Err() != nil, errors.Is(err, client.ErrOutcomeUnknown), errors.Is(err, adscodec.CodeTargetPortNotFound), errors.Is(err, adscodec.CodeTargetMachineNotFound):
		return false
	}
	return errors.As(err, &code) || errors.Is(err, client.ErrFileChanged) || errors.Is(err, client.ErrLimit) || errors.Is(err, client.ErrDirectory)
}

// content reads a file of limit bytes at most.
func content(ctx context.Context, f *client.Files, path string, limit int64) ([]byte, error) {
	w := &bounded{left: limit}
	if _, err := f.ReadFile(ctx, native(path), w, client.ReadOptions{}); err != nil {
		return nil, err
	}
	return w.Bytes(), nil
}

type bounded struct {
	bytes.Buffer
	left int64
}

func (w *bounded) Write(b []byte) (int, error) {
	if w.left -= int64(len(b)); w.left < 0 {
		return 0, fmt.Errorf("%w: more than %d bytes", ErrLimit, MaxBytes)
	}
	return w.Buffer.Write(b)
}

func native(p string) string { return strings.ReplaceAll(p, "/", `\`) }

// entry is a file as the device lists it.
type entry struct {
	path string
	adscodec.FileEntry
	problem string // why no request can name it
}

// version is the file for a comparison. The size is the 64 bits that the device reports.
func (e entry) version() Version { return Version{e.Size, e.Modified} }

// tree is what the boot directory has. The keys are folded paths.
type tree struct {
	files map[string]entry
	dirs  map[string]string
}

// walk lists the boot directory and all below it.
func walk(ctx context.Context, f *client.Files) (*tree, error) {
	t := &tree{files: map[string]entry{}, dirs: map[string]string{"": ""}}
	for todo := []string{""}; len(todo) > 0; todo = todo[1:] {
		dir := todo[0]
		if dir != "" {
			dir += "/"
		}
		list, err := f.List(ctx, native(dir)+"*")
		if err != nil {
			return nil, err
		}
		for _, e := range list {
			p := dir + string(e.Name)
			k, x := fold(p), entry{path: p, FileEntry: e}
			_, twin := t.files[k]
			_, twinDir := t.dirs[k]
			// What has a problem is listed as a file also when it is a directory: what is in it
			// is missing.
			err := checkPath(p)
			switch {
			case err != nil:
				x.path, x.problem = strings.Trim(strconv.QuoteToASCII(p), `"`), err.Error()
				k = "\x00" + p
			case twin || twinDir:
				x.problem = "another name differs in case only"
				k = "\x00" + p
			case e.IsDir():
				t.dirs[k] = p
				todo = append(todo, p)
				continue
			}
			t.files[k] = x
		}
		if len(t.files) > MaxFiles || len(t.dirs) > MaxFiles {
			return nil, fmt.Errorf("%w: more than %d files or directories", ErrLimit, MaxFiles)
		}
	}
	return t, nil
}

// changes says what differs from a later listing.
func (t *tree) changes(now *tree) []string {
	var out []string
	for k, e := range t.files {
		switch n, ok := now.files[k]; {
		case !ok:
			out = append(out, e.path+": gone")
		case n.Size != e.Size || !n.Modified.Equal(e.Modified):
			out = append(out, e.path+": changed")
		}
	}
	for k, e := range now.files {
		if _, ok := t.files[k]; !ok {
			out = append(out, e.path+": new")
		}
	}
	for k, d := range t.dirs {
		if _, ok := now.dirs[k]; !ok {
			out = append(out, d+": gone")
		}
	}
	for k, d := range now.dirs {
		if _, ok := t.dirs[k]; !ok {
			out = append(out, d+": new")
		}
	}
	slices.Sort(out)
	return out
}

// same reports whether a file of the device has these bytes.
func same(ctx context.Context, f *client.Files, path string, want []byte) (bool, error) {
	b, err := content(ctx, f, path, int64(len(want)))
	if errors.Is(err, ErrLimit) {
		return false, nil // it has more
	}
	return bytes.Equal(b, want), err
}

// leftOut returns the paths of except as a set. Each has to be one of keys.
func leftOut(except, keys []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, p := range except {
		k := fold(p) // a name with a problem has "\" in the archive
		if !slices.Contains(keys, k) {
			k = strings.ReplaceAll(k, `\`, "/")
		}
		if !slices.Contains(keys, k) {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, p)
		}
		out[k] = true
	}
	return out, nil
}
