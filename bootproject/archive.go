// SPDX-License-Identifier: MIT

// Package bootproject keeps the boot project of a TwinCAT device in an archive, compares
// such archives, and puts them back.
//
// An archive is never a state of one moment: the files are read one after the other. A
// restore replaces the program that a machine runs after its next start. ADR 0017 has the
// rules.
package bootproject

import (
	"archive/zip"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/exactjson"
)

// Errors of this package. Match them with [errors.Is].
var (
	// ErrArchive reports a file that is no archive, is damaged, or contradicts itself, and an
	// [Archive] in memory that no file could have.
	ErrArchive = errors.New("bootproject: invalid archive")
	// ErrLimit reports more files or bytes than this package takes.
	ErrLimit = errors.New("bootproject: over the limit")
	// ErrNotFound reports a path to leave out that the archive or the device does not have.
	ErrNotFound = errors.New("bootproject: no such file")
)

// Limits of an archive. A file is input from a stranger. All of it is kept in memory.
const (
	MaxBytes = 512 << 20 // of all files together
	MaxFiles = 10_000    // and as many directories
	// MaxArchive is how many bytes an archive has as a file: those of its files, which
	// may not be packed, of its manifest and of its directory.
	MaxArchive = MaxBytes + 2*maxIndex
	// maxDirectory is how many bytes the directory of the ZIP has: an entry of it has 46
	// bytes and its path, and no path of a device comes near the rest.
	maxDirectory = (MaxFiles + 1) * 512
	maxDepth     = 16
	maxIndex     = 32 << 20 // of manifest.json
	// maxChanged is how many files can have changed while a backup was taken: each can
	// be new, gone or different.
	maxChanged = 2 * MaxFiles
)

const (
	format   = "otfabric-ads-boot-project"
	version  = 1
	manifest = "manifest.json"
	folder   = "boot/"
)

// Archive is what the boot directory of a device had.
type Archive struct {
	Taken  Taken
	Device Device
	// Files are sorted by their paths.
	Files []File
	// Directories are all directories below the boot directory, sorted.
	Directories []string
}

// Taken says how the files were read.
type Taken struct {
	By         string // the program, such as "adsctl v0.20.0"
	Begin, End time.Time
	// Changed has what was new, gone or different when the directories were listed again at
	// the end, such as "Plc/Port_851.app: changed".
	Changed []string
}

// Device is where the files are from.
type Device struct {
	NetID   ams.NetID
	Name    string // of its system service, when it has one
	Version string
}

// File is one file of the boot directory.
type File struct {
	Path     string // below the boot directory, with "/"
	Modified time.Time
	SHA256   [sha256.Size]byte
	Data     []byte
	// Missing says why it has no content: it could not be read, or was left out.
	Missing string
}

// Complete reports whether every file has its content, and none changed meanwhile.
func (a *Archive) Complete() bool {
	return len(a.Taken.Changed) == 0 && !slices.ContainsFunc(a.Files, func(f File) bool { return f.Missing != "" })
}

// The manifest has names of its own, so that a change of the API does not change it.
type (
	manifestJSON struct {
		Format      string     `json:"format"`
		Version     int        `json:"version"`
		Complete    bool       `json:"complete"`
		Taken       takenJSON  `json:"taken"`
		Device      deviceJSON `json:"device"`
		Directories []string   `json:"directories"`
		Files       []fileJSON `json:"files"`
	}
	takenJSON struct {
		By      string    `json:"by,omitempty"`
		Begin   time.Time `json:"begin"`
		End     time.Time `json:"end"`
		Changed []string  `json:"changed,omitempty"`
	}
	deviceJSON struct {
		NetID   string `json:"netId"`
		Name    string `json:"name,omitempty"`
		Version string `json:"version,omitempty"`
	}
	fileJSON struct {
		Path     string    `json:"path"`
		Size     int       `json:"size"`
		Modified time.Time `json:"modified"`
		SHA256   string    `json:"sha256,omitempty"`
		Missing  string    `json:"missing,omitempty"`
	}
)

var manifestNames = exactjson.Of(reflect.TypeFor[manifestJSON]())

func invalid(form string, args ...any) error {
	return fmt.Errorf("%w: %w", ErrArchive, fmt.Errorf(form, args...))
}

// checkPath takes what can be a path below the boot directory on every device.
func checkPath(p string) error {
	if err := adscodec.CheckFilePath(p, false); err != nil {
		return err
	}
	if strings.ContainsAny(p, `\:<>|"`) {
		return fmt.Errorf("%w: a character that Windows has no file names with", adscodec.ErrValue)
	}
	parts := strings.Split(p, "/")
	if len(parts) > maxDepth {
		return fmt.Errorf("%w: more than %d levels", adscodec.ErrValue, maxDepth)
	}
	for _, s := range parts {
		// Windows drops a dot and a blank at the end, so two paths could be one file.
		if s == "" || strings.HasSuffix(s, ".") || strings.HasSuffix(s, " ") {
			return fmt.Errorf("%w: %q as a part of a path", adscodec.ErrValue, s)
		}
		if deviceName(s) || shortName(s) {
			return fmt.Errorf("%w: %q is a device or a short name for Windows", adscodec.ErrValue, s)
		}
	}
	return nil
}

// deviceName reports whether Windows takes a part of a path for a device and not for a
// file: CON, PRN, AUX, NUL, COM1 to COM9 and LPT1 to LPT9, in any case, and also with an
// extension. What a TwinCAT device does with such a path is not documented, so no
// archive has one: this is a precaution.
func deviceName(s string) bool {
	base, _, _ := strings.Cut(s, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	return len(base) == 4 && (base[:3] == "COM" || base[:3] == "LPT") && base[3] >= '1' && base[3] <= '9'
}

// shortName reports whether a part of a path has the form of the short name that
// Windows gives a file beside its own, such as PROGRA~1 or REPORT~2.XML: at most eight
// characters that end in a tilde and digits, and an extension of at most three. Such a
// name can be another file than the archive means. This is a precaution as well.
func shortName(s string) bool {
	base, ext, _ := strings.Cut(s, ".")
	i := strings.LastIndexByte(base, '~')
	if i < 0 || len(base) > 8 || len(ext) > 3 || strings.Contains(ext, ".") || i == len(base)-1 {
		return false
	}
	return strings.Trim(base[i+1:], "0123456789") == ""
}

// fold makes the paths equal that are one file for Windows. Paths are ASCII.
func fold(p string) string { return strings.ToLower(p) }

func parent(p string) string { return p[:max(0, strings.LastIndexByte(p, '/'))] }

// check reports what no archive can have. A missing file can have any path: it may be missing
// because of it.
func (a *Archive) check() error {
	if len(a.Files) > MaxFiles || len(a.Directories) > MaxFiles {
		return fmt.Errorf("%w: %d files and %d directories, %d of each at most", ErrLimit, len(a.Files), len(a.Directories), MaxFiles)
	}
	if len(a.Taken.Changed) > maxChanged {
		return fmt.Errorf("%w: %d files that changed, %d at most", ErrLimit, len(a.Taken.Changed), maxChanged)
	}
	dirs, seen, missing, total := map[string]bool{"": true}, map[string]bool{}, map[string]bool{}, 0
	for _, d := range a.Directories {
		if err := checkPath(d); err != nil {
			return invalid("directory %q: %w", d, err)
		}
		if dirs[fold(d)] {
			return invalid("directory %q is there twice", d)
		}
		dirs[fold(d)] = true
	}
	for _, d := range a.Directories {
		if !dirs[fold(parent(d))] {
			return invalid("directory %q is in none", d)
		}
	}
	for _, f := range a.Files {
		if f.Missing != "" {
			if f.Data != nil || f.SHA256 != [sha256.Size]byte{} {
				return invalid("file %q is missing and has content", f.Path)
			}
			if missing[f.Path] {
				return invalid("file %q is there twice", f.Path)
			}
			missing[f.Path] = true
			continue
		}
		if err := checkPath(f.Path); err != nil {
			return invalid("file %q: %w", f.Path, err)
		}
		switch k := fold(f.Path); {
		case seen[k]:
			return invalid("file %q is there twice", f.Path)
		case dirs[k]:
			return invalid("%q is a file and a directory", f.Path)
		case !dirs[fold(parent(f.Path))]:
			return invalid("file %q is in no directory", f.Path)
		case sha256.Sum256(f.Data) != f.SHA256:
			return invalid("file %q does not have its checksum", f.Path)
		default:
			seen[k] = true
		}
		if total += len(f.Data); total > MaxBytes {
			return fmt.Errorf("%w: more than %d bytes", ErrLimit, MaxBytes)
		}
	}
	return nil
}

// Write writes the archive as a ZIP. It refuses one that [Read] would not take.
func (a *Archive) Write(w io.Writer) error {
	if err := a.check(); err != nil {
		return err
	}
	return a.write(w)
}

// write writes an archive that was checked.
func (a *Archive) write(w io.Writer) error {
	m := manifestJSON{
		Format: format, Version: version, Complete: a.Complete(), Directories: a.Directories,
		Taken:  takenJSON{a.Taken.By, a.Taken.Begin, a.Taken.End, a.Taken.Changed},
		Device: deviceJSON{a.Device.NetID.String(), a.Device.Name, a.Device.Version},
	}
	for _, f := range a.Files {
		j := fileJSON{Path: f.Path, Size: len(f.Data), Modified: f.Modified, Missing: f.Missing}
		if f.Missing == "" {
			j.SHA256 = hex.EncodeToString(f.SHA256[:])
		}
		m.Files = append(m.Files, j)
	}
	index, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		return invalid("%w", err)
	}
	z := zip.NewWriter(w)
	add := func(name string, modified time.Time, b []byte) error {
		e, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: modified})
		if err == nil {
			_, err = e.Write(b)
		}
		return err
	}
	err = add(manifest, a.Taken.End, append(index, '\n'))
	for _, f := range a.Files {
		if err == nil && f.Missing == "" {
			err = add(folder+f.Path, f.Modified, f.Data)
		}
	}
	if err = cmp.Or(err, z.Close()); err != nil {
		return fmt.Errorf("write the archive: %w", err)
	}
	return nil
}

// directory reads what the end of a ZIP says about its directory, as archive/zip finds
// it, and refuses an archive, a directory or a number of entries that is over the limits
// before that package reads the directory: it makes a value of every entry, however many
// the end counts, from where the directory begins. What is no ZIP is left to it.
func directory(r io.ReaderAt, size int64) error {
	const (
		end     = 22 // bytes of the record at the end, without its comment
		locator = 20 // of the one before it that says where the record of ZIP64 is
		end64   = 56
	)
	if size > MaxArchive {
		return fmt.Errorf("%w: an archive of %d bytes, %d at most", ErrLimit, size, MaxArchive)
	}
	var tail []byte
	at := int64(-1) // where the record at the end begins
	for _, n := range []int64{1024, 65 * 1024} {
		n = min(n, size)
		tail = make([]byte, n)
		if _, err := r.ReadAt(tail, size-n); err != nil && err != io.EOF {
			return invalid("%w", err)
		}
		for i := len(tail) - end; i >= 0; i-- {
			if string(tail[i:i+4]) == "PK\x05\x06" {
				if comment := int(binary.LittleEndian.Uint16(tail[i+end-2:])); i+end+comment <= len(tail) {
					at, tail = size-n+int64(i), tail[i:]
				}
				break
			}
		}
		if at >= 0 || n == size {
			break
		}
	}
	if at < 0 {
		return nil
	}
	records := uint64(binary.LittleEndian.Uint16(tail[10:]))
	length, begin := uint64(binary.LittleEndian.Uint32(tail[12:])), uint64(binary.LittleEndian.Uint32(tail[16:]))
	last := uint64(at) // where the directory can reach to at most, wherever a record of ZIP64 is
	within := func(records, length, begin, end uint64) error {
		// The entries are read from where the directory begins: the place that the end
		// names, or the one that its length gives when something stands before the ZIP, from
		// where the record is that says all this.
		for _, from := range []uint64{begin, end - length} {
			if from <= last { // no place is over it, and none is under 0
				length = max(length, last-from)
			}
		}
		if records > MaxFiles+1 || length > maxDirectory {
			return fmt.Errorf("%w: %d files in a directory of %d bytes, %d files in %d bytes at most", ErrLimit, records, length, MaxFiles+1, maxDirectory)
		}
		return nil
	}
	large := records == 0xFFFF || length == 0xFFFFFFFF || begin == 0xFFFFFFFF
	if large || length == 0xFFFF { // Go 1.26 takes the last one for ZIP64 too
		var l [locator]byte
		if n, _ := r.ReadAt(l[:], max(at-locator, 0)); at >= locator && n == locator && string(l[:4]) == "PK\x06\x07" &&
			binary.LittleEndian.Uint32(l[4:]) == 0 && binary.LittleEndian.Uint32(l[16:]) == 1 {
			var e [end64]byte
			far := binary.LittleEndian.Uint64(l[8:])
			n := 0
			if far <= math.MaxInt64 {
				n, _ = r.ReadAt(e[:], min(int64(far), size))
			}
			if n == end64 && string(e[:4]) == "PK\x06\x06" {
				if err := within(binary.LittleEndian.Uint64(e[32:]), binary.LittleEndian.Uint64(e[40:]), binary.LittleEndian.Uint64(e[48:]), far); err != nil {
					return err
				}
			}
			if large && far <= math.MaxInt64 { // else archive/zip takes the numbers of the older end
				return nil // what is wrong with the record, archive/zip says
			}
		}
	}
	return within(records, length, begin, last)
}

// Read reads an archive, and checks that it is whole and does not contradict itself. It can
// be from anybody: nothing in it proves who made it. Nothing is written to a disk.
func Read(r io.ReaderAt, size int64) (*Archive, error) {
	if err := directory(r, size); err != nil {
		return nil, err
	}
	z, err := zip.NewReader(r, size)
	if err != nil {
		return nil, invalid("%w", err)
	}
	if len(z.File) > MaxFiles+1 {
		return nil, fmt.Errorf("%w: %d files", ErrLimit, len(z.File))
	}
	entries := map[string]*zip.File{}
	for _, f := range z.File {
		if entries[f.Name] != nil {
			return nil, invalid("%q is there twice", f.Name)
		}
		entries[f.Name] = f
	}
	index, err := unpack(entries, manifest, maxIndex)
	if err != nil {
		return nil, err
	}
	// Counted before anything is made of them: an entry is small in the file. The names
	// are those of the manifest letter for letter, and none is there twice: what is
	// counted is what is decoded. Until then the manifest has cost its bytes and no more.
	files, directories, changed := 0, 0, 0
	err = exactjson.Elements(index, manifestNames, func(keys [][]byte) error {
		switch {
		case len(keys) == 1 && string(keys[0]) == "files":
			files++
		case len(keys) == 1 && string(keys[0]) == "directories":
			directories++
		case len(keys) == 2 && string(keys[0]) == "taken":
			changed++
		}
		if files > MaxFiles || directories > MaxFiles || changed > maxChanged {
			return fmt.Errorf("%w: more than %d files or directories, or than %d files that changed", ErrLimit, MaxFiles, maxChanged)
		}
		return nil
	})
	if errors.Is(err, exactjson.ErrName) || errors.Is(err, exactjson.ErrSyntax) {
		return nil, invalid("%s: %w", manifest, err)
	} else if err != nil {
		return nil, err
	}
	// The lists have their size from the start: one that grows is allocated several times.
	m := manifestJSON{Directories: make([]string, 0, directories), Files: make([]fileJSON, 0, files)}
	if err := json.Unmarshal(index, &m); err != nil {
		return nil, invalid("%s: %w", manifest, err)
	}
	if m.Format != format || m.Version != version {
		return nil, invalid("format %q, version %d; want %q, version %d", m.Format, m.Version, format, version)
	}
	a := &Archive{Taken: Taken(m.Taken), Directories: m.Directories, Device: Device{Name: m.Device.Name, Version: m.Device.Version}}
	if a.Device.NetID, err = ams.ParseNetID(m.Device.NetID); err != nil {
		return nil, invalid("%w", err)
	}
	left := MaxBytes
	a.Files = make([]File, 0, len(m.Files))
	for _, j := range m.Files {
		f := File{Path: j.Path, Modified: j.Modified, Missing: j.Missing}
		if j.Missing == "" {
			if j.Size < 0 || j.Size > left {
				return nil, fmt.Errorf("%w: file %q has %d bytes", ErrLimit, j.Path, j.Size)
			}
			left -= j.Size
			if f.Data, err = unpack(entries, folder+j.Path, j.Size); err != nil {
				return nil, err
			}
			sum, err := hex.DecodeString(j.SHA256)
			if err != nil || len(sum) != len(f.SHA256) || len(f.Data) != j.Size {
				return nil, invalid("file %q does not have its size, or no checksum", j.Path)
			}
			f.SHA256 = [sha256.Size]byte(sum)
		} else if j.Size != 0 || j.SHA256 != "" {
			return nil, invalid("file %q is missing and has content", j.Path)
		}
		a.Files = append(a.Files, f)
	}
	if len(entries) > 0 {
		return nil, invalid("%d files that %s does not have", len(entries), manifest)
	}
	if err := a.check(); err != nil {
		return nil, err
	}
	if m.Complete != a.Complete() {
		return nil, invalid("it says that complete is %t", m.Complete)
	}
	return a, nil
}

// unpack takes a file out of entries and returns its content, of limit bytes at most.
func unpack(entries map[string]*zip.File, name string, limit int) ([]byte, error) {
	e := entries[name]
	if e == nil {
		return nil, invalid("no %q", name)
	}
	delete(entries, name)
	r, err := e.Open()
	if err != nil {
		return nil, invalid("%q: %w", name, err)
	}
	defer func() { _ = r.Close() }()
	b, err := exactjson.Read(r, limit)
	switch {
	case errors.Is(err, exactjson.ErrSize):
		return nil, invalid("%q has more than %d bytes", name, limit)
	case err != nil:
		return nil, invalid("%q: %w", name, err)
	}
	return b, nil
}

// Status says how a file of an archive compares with another archive or a device.
type Status string

// The states of a file.
const (
	Same       Status = "same"
	Differs    Status = "differs"
	Missing    Status = "missing"            // the other side does not have it
	OnlyThere  Status = "only there"         // the archive does not have it
	NoContent  Status = "not in the archive" // it is listed there as missing
	LeftOut    Status = "left out"           // by the caller
	Unreadable Status = "unreadable"         // the device has it and did not give its content
	// NoDirectory is for a file whose directory the device does not have. No request that
	// makes one is published, so a restore cannot.
	NoDirectory Status = "no directory"
	// OtherKind is for a path that is a file on one side and a directory on the other.
	OtherKind Status = "file and directory"
)

// Difference is what is known about one path.
type Difference struct {
	Path   string
	Status Status
	Detail string // in words, what else there is to say
	// Old and New are the sizes, with the times of the last change.
	Old, New Version
}

// Version is a file on one side. It is zero when that side does not have it.
type Version struct {
	Size     uint64 // in bytes, as the device or the archive has it
	Modified time.Time
}

// Diff compares two archives by the content of their files, without a device. The result has
// every file of both, sorted by path.
func Diff(old, now *Archive) []Difference {
	other := map[string]File{}
	for _, f := range now.Files {
		other[fold(f.Path)] = f
	}
	var out []Difference
	for _, f := range old.Files {
		x := Difference{Path: f.Path, Old: f.version()}
		g, ok := other[fold(f.Path)]
		delete(other, fold(f.Path))
		switch x.New = g.version(); {
		case f.Missing != "":
			x.Status, x.Detail = NoContent, f.Missing
		case !ok:
			x.Status = Missing
		case g.Missing != "":
			x.Status, x.Detail = Unreadable, g.Missing
		case f.SHA256 == g.SHA256:
			x.Status = Same
		default:
			x.Status = Differs
		}
		out = append(out, x)
	}
	for _, g := range other {
		out = append(out, Difference{Path: g.Path, Status: OnlyThere, Detail: g.Missing, New: g.version()})
	}
	sortByPath(out)
	return out
}

func (f File) version() Version { return Version{uint64(len(f.Data)), f.Modified} }

func sortByPath(d []Difference) {
	slices.SortFunc(d, func(a, b Difference) int { return cmp.Compare(a.Path, b.Path) })
}
