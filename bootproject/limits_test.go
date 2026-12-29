// SPDX-License-Identifier: MIT

package bootproject

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/internal/measure"
	"github.com/otfabric/go-ads/server"
)

// boundary is one thing that a limit counts: with gives what the package says to an
// input that has n of it. An input with as many as the limit is taken, and one with one
// more is refused, with ErrLimit when refused does not say with what else.
type boundary struct {
	of      string
	limit   int
	with    func(t *testing.T, n int) error
	refused error
	large   bool // it needs the memory of an archive of MaxBytes: see ADS_LARGE_FILES_REQUIRED
	slow    bool // not run with the race detector, unless large files are
}

// zeros is a file of zeros, of any size.
type zeros struct{}

func (zeros) ReadAt(p []byte, _ int64) (int, error) {
	clear(p)
	return len(p), nil
}

// Every limit of the package, by its name in the source, with the inputs that have
// exactly as many as it allows and one more: in an archive in memory, which is checked
// before it is written, compared or restored, in the file of one, and in what a device
// lists. A limit that is added to the package and not here fails the test.
func TestEveryLimitAtItAndOneOver(t *testing.T) {
	const megabyte = 1 << 20
	block := make([]byte, megabyte)
	sums := map[int][sha256.Size]byte{megabyte: sha256.Sum256(block), 1: sha256.Sum256(block[:1]), 0: sha256.Sum256(nil)}
	// n bytes in files of a megabyte, and of one byte for the rest.
	files := func(n int) (list []File) {
		for i := range n / megabyte {
			list = append(list, File{Path: fmt.Sprintf("m%d", i), Modified: day, Data: block, SHA256: sums[megabyte]})
		}
		for i := range n % megabyte {
			list = append(list, File{Path: fmt.Sprintf("b%d", i), Modified: day, Data: block[:1], SHA256: sums[1]})
		}
		return list
	}
	empty := func(n int) (list []File) {
		for i := range n {
			list = append(list, File{Path: fmt.Sprintf("f%d", i), Modified: day, Data: []byte{}, SHA256: sums[0]})
		}
		return list
	}
	numbered := func(n int, form string) (list []string) {
		for i := range n {
			list = append(list, fmt.Sprintf(form, i))
		}
		return list
	}
	// The manifest of an archive of nothing, with lists in it.
	manifestOf := func(changed, directories, files string) string {
		return fmt.Sprintf(`{"format":%q,"version":1,"complete":true,"taken":{"begin":"2026-12-28T10:00:00Z","end":"2026-12-28T10:00:00Z"%s},"device":{"netId":"192.0.2.10.1.1"},"directories":[%s],"files":[%s]}`,
			format, changed, directories, files)
	}
	quoted := func(n int, form string) string { return `"` + strings.Join(numbered(n, form), `","`) + `"` }
	// The ZIP of an archive that was made in memory, without the check of Write.
	unchecked := func(t *testing.T, a *Archive) []byte {
		var b bytes.Buffer
		if err := a.write(&b); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	// What a device lists: n entries in the boot directory, files or directories with
	// nothing in them. The device is that of one test, which ends with it.
	listed := func(t *testing.T, n int, directories bool) (err error) {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			r := connect(t, nil)
			calls := 0
			if err := errors.Join(r.s.ServeFiles(nil), r.s.HandleChange(adscodec.GroupFileFind, func(context.Context, server.Request) ([]byte, error) {
				switch calls++; {
				case calls <= n:
					return adscodec.FileEntry{Handle: 1, Name: fmt.Append(nil, calls), Attributes: adscodec.FileAttributes(directories, false)}.Append(nil)
				case (calls-n)%2 == 0: // the list of one of the directories: it has itself
					return adscodec.FileEntry{Handle: 1, Name: []byte("."), Attributes: adscodec.FileAttributes(true, false)}.Append(nil)
				}
				return nil, adscodec.CodeNotFound // the end of a list
			})); err != nil {
				t.Fatal(err)
			}
			var tree *tree
			if tree, err = walk(t.Context(), r.c.BootFiles()); err == nil && len(tree.files)+len(tree.dirs)-1 != n {
				t.Errorf("%d files and %d directories for %d entries", len(tree.files), len(tree.dirs)-1, n)
			}
		})
		return err
	}

	limits := map[string][]boundary{
		"MaxBytes": {
			{of: "bytes of the files of an archive in memory", limit: MaxBytes, large: true, with: func(t *testing.T, n int) error {
				return archive(files(n)...).check()
			}},
			{of: "bytes of the files of the file of an archive", limit: MaxBytes, large: true, with: func(t *testing.T, n int) error {
				_, err := read(unchecked(t, archive(files(n)...)))
				return err
			}},
			{of: "bytes that a device gives, after those of the files before", limit: MaxBytes, with: func(t *testing.T, n int) error {
				w := &bounded{left: MaxBytes - int64(n-8)}
				_, err := w.Write(block[:8])
				return err
			}},
		},
		"MaxFiles": {
			{of: "files of an archive in memory", limit: MaxFiles, with: func(t *testing.T, n int) error { return archive(empty(n)...).check() }},
			{of: "directories of an archive in memory", limit: MaxFiles, with: func(t *testing.T, n int) error {
				a := archive()
				a.Directories = numbered(n, "d%d")
				return a.check()
			}},
			{of: "files of the file of an archive", limit: MaxFiles, slow: true, with: func(t *testing.T, n int) error {
				_, err := read(unchecked(t, archive(empty(n)...)))
				return err
			}},
			{of: "files of a manifest", limit: MaxFiles, slow: true, with: func(t *testing.T, n int) error {
				// They are counted before the ZIP is asked for them.
				list := strings.Join(numbered(n, `{"path":"f%d","size":0,"modified":"2026-12-28T10:00:00Z","missing":"x"}`), ",")
				_, err := read(zipped(t, entry1{manifest, strings.Replace(manifestOf("", "", list), `"complete":true`, `"complete":false`, 1)}))
				return err
			}},
			{of: "directories of a manifest", limit: MaxFiles, slow: true, with: func(t *testing.T, n int) error {
				_, err := read(zipped(t, entry1{manifest, manifestOf("", quoted(n, "d%d"), "")}))
				return err
			}},
			{of: "entries of a ZIP, of which one is the manifest", limit: MaxFiles + 1, slow: true, with: func(t *testing.T, n int) error {
				b := unchecked(t, archive(empty(n-1)...))
				return directory(bytes.NewReader(b), int64(len(b)))
			}},
			{of: "files that a device lists", limit: MaxFiles, slow: true, with: func(t *testing.T, n int) error { return listed(t, n, false) }},
			// The boot directory itself is one of them.
			{of: "directories that a device lists", limit: MaxFiles - 1, slow: true, with: func(t *testing.T, n int) error { return listed(t, n, true) }},
		},
		"MaxArchive": {
			{of: "bytes of the file of an archive", limit: MaxArchive, with: func(t *testing.T, n int) error {
				// What is asked of a file before anything else: nothing of it is a ZIP
				// here, which archive/zip says afterwards.
				return directory(zeros{}, int64(n))
			}},
		},
		"maxDirectory": {
			{of: "bytes of the directory of a ZIP", limit: maxDirectory, slow: true, with: func(t *testing.T, n int) error {
				// The entries of an archive of 100 files, with comments that fill it.
				a := archive(empty(100)...)
				plain := unchecked(t, a)
				length := int(binary.LittleEndian.Uint32(plain[len(plain)-22+12:]))
				b := commented(t, plain, n-length)
				if got := int(binary.LittleEndian.Uint32(b[len(b)-22+12:])); got != n {
					t.Fatalf("a directory of %d bytes, want %d", got, n)
				}
				_, err := read(b)
				return err
			}},
		},
		"maxDepth": {
			{of: "levels of the path of a file", limit: maxDepth, refused: ErrArchive, with: func(t *testing.T, n int) error {
				a := archive()
				a.Directories = nil
				for i := 1; i < n; i++ {
					a.Directories = append(a.Directories, strings.TrimSuffix(strings.Repeat("d/", i), "/"))
				}
				f := empty(1)[0]
				f.Path = strings.Repeat("d/", n-1) + "f"
				a.Files = []File{f}
				return a.check()
			}},
			{of: "levels of the path of a directory", limit: maxDepth, refused: ErrArchive, with: func(t *testing.T, n int) error {
				a := archive()
				a.Directories = nil
				for i := 1; i <= n; i++ {
					a.Directories = append(a.Directories, strings.TrimSuffix(strings.Repeat("d/", i), "/"))
				}
				return a.check()
			}},
		},
		"maxIndex": {
			{of: "bytes of a manifest", limit: maxIndex, slow: true, refused: ErrArchive, with: func(t *testing.T, n int) error {
				text := manifestOf("", "", "")
				_, err := read(zipped(t, entry1{manifest, text + strings.Repeat(" ", n-len(text))}))
				return err
			}},
		},
		"maxChanged": {
			{of: "files that changed, of an archive in memory", limit: maxChanged, with: func(t *testing.T, n int) error {
				a := archive()
				a.Taken.Changed = numbered(n, "f%d")
				return a.check()
			}},
			{of: "files that changed, of a manifest", limit: maxChanged, slow: true, with: func(t *testing.T, n int) error {
				_, err := read(zipped(t, entry1{manifest, strings.Replace(manifestOf(`,"changed":[`+quoted(n, "f%d")+`]`, "", ""), `"complete":true`, `"complete":false`, 1)}))
				return err
			}},
		},
	}

	names, err := measure.Limits(".")
	if err != nil {
		t.Fatal(err)
	}
	if known := slices.Sorted(maps.Keys(limits)); !slices.Equal(names, known) {
		t.Fatalf("the package has the limits %v, and the test has %v", names, known)
	}
	for _, name := range names {
		for _, b := range limits[name] {
			if b.large && os.Getenv("ADS_LARGE_FILES_REQUIRED") == "" {
				t.Logf("%s, %s: not run: set ADS_LARGE_FILES_REQUIRED=1 on a machine with 2 GiB of memory to spare", name, b.of)
				continue
			}
			if b.slow && measure.Race && os.Getenv("ADS_LARGE_FILES_REQUIRED") == "" {
				t.Logf("%s, %s: not run with the race detector: set ADS_LARGE_FILES_REQUIRED=1", name, b.of)
				continue
			}
			if err := b.with(t, b.limit); err != nil {
				t.Errorf("%s: %d %s: %v", name, b.limit, b.of, err)
			}
			if err := b.with(t, b.limit+1); !errors.Is(err, cmp.Or(b.refused, ErrLimit)) {
				t.Errorf("%s: %d %s, one more than the limit: %v", name, b.limit+1, b.of, err)
			}
		}
	}
}

// commented is a ZIP again, with more bytes of comments of its entries: they are in its
// directory, and nowhere else.
func commented(t *testing.T, b []byte, more int) []byte {
	t.Helper()
	in, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	for _, f := range in.File {
		h := f.FileHeader
		h.Comment = strings.Repeat("c", min(more, 60000))
		more -= len(h.Comment)
		w, err := z.CreateRaw(&h)
		if err != nil {
			t.Fatal(err)
		}
		r, err := f.OpenRaw()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(w, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil || more != 0 {
		t.Fatal(err, more)
	}
	return out.Bytes()
}
