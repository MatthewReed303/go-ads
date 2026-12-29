// SPDX-License-Identifier: MIT

package bootproject

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/exactjson"
	"github.com/otfabric/go-ads/internal/measure"
)

var (
	netID = ams.NetID{192, 0, 2, 10, 1, 1}
	day   = time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
)

func file(path, data string) File {
	return File{Path: path, Modified: day, Data: []byte(data), SHA256: sha256.Sum256([]byte(data))}
}

func archive(files ...File) *Archive {
	return &Archive{Taken: Taken{By: "test", Begin: day, End: day.Add(time.Second)}, Device: Device{netID, "PLC", "3.1.4024"}, Files: files, Directories: []string{"Plc"}}
}

func written(t *testing.T, a *Archive) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := a.Write(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func read(b []byte) (*Archive, error) { return Read(bytes.NewReader(b), int64(len(b))) }

func TestArchive(t *testing.T) {
	a := archive(file("CurrentConfig.xml", "<x/>"), file("Plc/Port_851.app", "program"), file("Plc/empty", ""))
	got, err := read(written(t, a))
	if err != nil {
		t.Fatal(err)
	}
	if got.Files[2].Data == nil || !got.Complete() {
		t.Errorf("%+v", got)
	}
	if !reflect.DeepEqual(got, a) {
		t.Errorf("got  %+v\nwant %+v", got, a)
	}

	a.Files[0] = File{Path: "CurrentConfig.xml", Modified: day, Missing: "busy"}
	a.Taken.Changed = []string{"Plc/Port_851.app: changed"}
	if got, err = read(written(t, a)); err != nil || got.Complete() || !reflect.DeepEqual(got, a) {
		t.Errorf("%+v, %v", got, err)
	}
}

func TestArchiveRefused(t *testing.T) {
	many := make([]File, MaxFiles+1)
	for name, tt := range map[string]struct {
		a    *Archive
		want error
	}{
		"parent":            {archive(file("../x", "")), ErrArchive},
		"absolute":          {archive(file("/x", "")), ErrArchive},
		"drive":             {archive(file("C:/x", "")), ErrArchive},
		"backslash":         {archive(file(`Plc\x`, "")), ErrArchive},
		"dot at the end":    {archive(file("Plc/x.", "")), ErrArchive},
		"pattern":           {archive(file("*", "")), ErrArchive},
		"device":            {archive(file("Plc/nul", "")), ErrArchive},
		"short name":        {archive(file("Plc/PORT_8~1.APP", "")), ErrArchive},
		"deep":              {archive(file(strings.Repeat("a/", maxDepth)+"x", "")), ErrArchive},
		"twice":             {archive(file("a", ""), file("A", "")), ErrArchive},
		"no directory":      {archive(file("Other/x", "")), ErrArchive},
		"file as directory": {archive(file("plc", "")), ErrArchive},
		"checksum":          {archive(File{Path: "a", Data: []byte("x")}), ErrArchive},
		"missing, content":  {archive(File{Path: "a", Data: []byte("x"), Missing: "why"}), ErrArchive},
		"missing twice":     {archive(File{Path: "a", Missing: "why"}, File{Path: "a", Missing: "why"}), ErrArchive},
		"directory twice":   {&Archive{Directories: []string{"a", "A"}}, ErrArchive},
		"directory in none": {&Archive{Directories: []string{"a/b"}}, ErrArchive},
		"directory path":    {&Archive{Directories: []string{".."}}, ErrArchive},
		"time":              {&Archive{Taken: Taken{Begin: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}}, ErrArchive},
		"many files":        {archive(many...), ErrLimit},
	} {
		if err := tt.a.Write(io.Discard); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	big := make([]byte, MaxBytes/8+1) // the same bytes in each file
	a, sum := archive(), sha256.Sum256(big)
	for i := range 8 {
		a.Files = append(a.Files, File{Path: fmt.Sprint(i), Data: big, SHA256: sum})
	}
	if err := a.check(); !errors.Is(err, ErrLimit) {
		t.Error("many bytes:", err)
	}
	a = archive(file("a", "x"))
	a.Taken.Changed = make([]string, maxChanged+1)
	if err := a.Write(io.Discard); !errors.Is(err, ErrLimit) {
		t.Error("many files that changed:", err)
	}
	full := errors.New("disk full")
	if err := archive(file("a", "x")).Write(failing{full}); !errors.Is(err, full) {
		t.Error(err)
	}
}

type failing struct{ err error }

func (f failing) Write([]byte) (int, error) { return 0, f.err }

// entry1 is a file of a ZIP.
type entry1 struct{ name, data string }

func zipped(t testing.TB, entries ...entry1) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, e := range entries {
		w, err := z.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// index is a manifest with one file "a" that has the content "x".
func index() string {
	return fmt.Sprintf(`{"format":%q,"version":1,"complete":true,"taken":{"begin":"2026-12-28T10:00:00Z","end":"2026-12-28T10:00:00Z"},"device":{"netId":"192.0.2.10.1.1"},"directories":[],"files":[{"path":"a","size":1,"modified":"2026-12-28T10:00:00Z","sha256":"%x"}]}`, format, sha256.Sum256([]byte("x")))
}

func TestReadRefused(t *testing.T) {
	a := entry1{folder + "a", "x"}
	change := func(old, now string) []byte {
		s := strings.Replace(index(), old, now, 1)
		if s == index() {
			t.Fatal("no", old)
		}
		return zipped(t, entry1{manifest, s}, a)
	}
	good := zipped(t, entry1{manifest, index()}, a)
	if _, err := read(good); err != nil {
		t.Fatal(err)
	}
	damaged := bytes.Clone(good)
	damaged[bytes.LastIndex(good, []byte("PK\x03\x04"))+30+len(folder)+1] ^= 0x55
	unknown := bytes.Clone(good) // a method of compression that nobody has
	unknown[bytes.LastIndex(good, []byte("PK\x01\x02"))+10] = 77
	many := make([]entry1, MaxFiles+2)
	for i := range many {
		many[i].name = fmt.Sprint(i)
	}
	for name, tt := range map[string]struct {
		b    []byte
		want error
	}{
		"no ZIP":            {[]byte("no"), ErrArchive},
		"cut":               {good[:len(good)-1], ErrArchive},
		"damaged":           {damaged, ErrArchive},
		"method":            {unknown, ErrArchive},
		"no manifest":       {zipped(t, a), ErrArchive},
		"no JSON":           {zipped(t, entry1{manifest, "x"}, a), ErrArchive},
		"more JSON":         {zipped(t, entry1{manifest, index() + "{}"}, a), ErrArchive},
		"unknown field":     {change(`"complete"`, `"extra":1,"complete"`), ErrArchive},
		"other format":      {change(format, "other"), ErrArchive},
		"other version":     {change(`"version":1`, `"version":2`), ErrArchive},
		"NetID":             {change("192.0.2.10.1.1", "x"), ErrArchive},
		"not complete":      {change("true", "false"), ErrArchive},
		"size too large":    {change(`"size":1`, `"size":2`), ErrArchive},
		"size too small":    {change(`"size":1`, `"size":0`), ErrArchive},
		"size negative":     {change(`"size":1`, `"size":-1`), ErrLimit},
		"size over limit":   {change(`"size":1`, `"size":999999999`), ErrLimit},
		"checksum":          {change(`"sha256":"2`, `"sha256":"3`), ErrArchive},
		"no checksum":       {change(`"sha256":"2`, `"sha256":"z`), ErrArchive},
		"missing with size": {change(`"size":1`, `"missing":"why","size":1`), ErrArchive},
		"no file":           {zipped(t, entry1{manifest, index()}), ErrArchive},
		"file too many":     {zipped(t, entry1{manifest, index()}, a, entry1{folder + "b", ""}), ErrArchive},
		"file twice":        {zipped(t, entry1{manifest, index()}, a, a), ErrArchive},
		"many":              {zipped(t, many...), ErrLimit},
	} {
		if got, err := read(tt.b); !errors.Is(err, tt.want) || got != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Whatever is read can be written, and is the same when it is read again.
func FuzzRead(f *testing.F) {
	f.Add(zipped(f, entry1{manifest, index()}, entry1{folder + "a", "x"}))
	f.Add([]byte("PK"))
	f.Fuzz(func(t *testing.T, b []byte) {
		a, err := read(b)
		if err != nil {
			return
		}
		again, err := read(written(t, a))
		if err != nil || len(again.Files) != len(a.Files) || again.Complete() != a.Complete() {
			t.Fatalf("%v: %+v, then %+v", err, a, again)
		}
	})
}

func TestDiff(t *testing.T) {
	gone := func(path string) File { return File{Path: path, Modified: day, Missing: "busy"} }
	old := archive(file("a", "1"), file("b", "2"), file("c", "3"), file("d", "4"), gone("e"))
	now := archive(file("A", "1"), file("b", "22"), file("e", "5"), file("f", "6"), gone("d"))
	one := func(n uint64) Version { return Version{n, day} }
	want := []Difference{
		{"a", Same, "", one(1), one(1)}, {"b", Differs, "", one(1), one(2)}, {"c", Missing, "", one(1), Version{}},
		{"d", Unreadable, "busy", one(1), one(0)}, {"e", NoContent, "busy", one(0), one(1)}, {"f", OnlyThere, "", Version{}, one(1)},
	}
	if got := Diff(old, now); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

// A device reports the size of a file in 64 bits, and a plan shows all of them.
func TestVersionSize(t *testing.T) {
	for _, size := range []uint64{0, 1, math.MaxInt64, math.MaxInt64 + 1, math.MaxUint64} {
		e := entry{FileEntry: adscodec.FileEntry{Size: size, Modified: day}}
		if got := e.version(); got != (Version{size, day}) || fmt.Sprint(got.Size) != strconv.FormatUint(size, 10) {
			t.Errorf("%d bytes: %+v", size, got)
		}
	}
}

// The files of a manifest are counted before anything is made of them.
func TestManifestCountedFirst(t *testing.T) {
	many := strings.TrimSuffix(strings.Repeat("{},", MaxFiles+1), ",")
	for name, text := range map[string]string{
		"files":       strings.Replace(index(), `"files":[`, `"files":[`+many+",", 1),
		"directories": strings.Replace(index(), `"directories":[`, `"directories":[`+strings.ReplaceAll(many, "{}", `""`), 1),
	} {
		b := zipped(t, entry1{manifest, text}, entry1{folder + "a", "x"})
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := read(b)
		runtime.ReadMemStats(&after)
		if n := after.TotalAlloc - before.TotalAlloc; !errors.Is(err, ErrLimit) || n > uint64(64*len(text)) {
			t.Errorf("%s: %d bytes allocated for a manifest of %d: %v", name, n, len(text), err)
		}
	}
	for _, text := range []string{`[[1]]`, strings.Repeat("[", 10_002)} {
		if _, err := read(zipped(t, entry1{manifest, text})); !errors.Is(err, ErrArchive) {
			t.Error(err)
		}
	}
}

// Names that Windows takes for a device, or for the short name of another file, are in
// no archive. What a device does with them is not documented.
func TestPathsOfWindows(t *testing.T) {
	for _, p := range []string{"CON", "con", "Prn", "AUX", "nul", "NUL.txt", "nul.tar.gz", "COM1", "com9.log", "LPT1", "lpt9", "aux .txt",
		"Plc/CON/x", "Plc/x/lpt3.bin", "PROGRA~1", "port_8~1.app", "A~12.X", "~1", "Plc/REPORT~2.XML/x"} {
		if err := checkPath(p); !errors.Is(err, adscodec.ErrValue) {
			t.Errorf("%q: %v", p, err)
		}
	}
	for _, p := range []string{"CONSOLE", "com", "COM0", "COM10", "LPT", "lpt0.txt", "nulls", "a.nul", "Plc/Port_851.app", "a~b", "a~", "a~1b",
		"longname~1.txt", "a~1.long", "a~1.b.c", "x.y~1", "Port_851~1.autostart"} {
		if err := checkPath(p); err != nil {
			t.Errorf("%q: %v", p, err)
		}
	}
}

// encoding/json takes the name of a member in any case and any number of times. A
// manifest has each name as it is written here, and once: what is counted is what is
// decoded.
func TestNamesAreExact(t *testing.T) {
	many := strings.TrimSuffix(strings.Repeat(`{"missing":"x"},`, 20*MaxFiles), ",")
	for name, text := range map[string]string{
		"Files":           strings.Replace(index(), `"files":[`, `"Files":[`+many+",", 1),
		"FILES":           strings.Replace(index(), `"files":[`, `"FILES":[`+many+",", 1),
		"a folded letter": strings.Replace(index(), `"files":[`, `"file`+"\u017f"+`":[`+many+",", 1),
		"Directories":     strings.Replace(index(), `"directories":[`, `"Directories":[`+strings.ReplaceAll(many, `{"missing":"x"}`, `"d"`), 1),
		"twice":           strings.Replace(index(), `"files":[`, strings.Repeat(`"files":[`+many[:len(many)/40]+`],`, 30)+`"files":[`, 1),
		"twice in a file": strings.Replace(index(), `"path":"a"`, `"path":"b","path":"a"`, 1),
		"Path":            strings.Replace(index(), `"path":"a"`, `"Path":"a"`, 1),
		"NetID":           strings.Replace(index(), `"netId"`, `"netid"`, 1),
		"unknown":         strings.Replace(index(), `"files":[`, `"more":[`+many+`],"files":[`, 1),
	} {
		b := zipped(t, entry1{manifest, text}, entry1{folder + "a", "x"})
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := read(b)
		runtime.ReadMemStats(&after)
		if !errors.Is(err, ErrArchive) || errors.Is(err, ErrLimit) {
			t.Errorf("%s: %v", name, err)
		}
		if n := after.TotalAlloc - before.TotalAlloc; n > uint64(64*len(text))+1<<20 {
			t.Errorf("%s: %d bytes allocated for a manifest of %d", name, n, len(text))
		}
	}
	if _, err := read(zipped(t, entry1{manifest, index()}, entry1{folder + "a", "x"})); err != nil {
		t.Error(err)
	}
}

// What Read takes of memory for the manifest goes by its bytes and by what it has in
// number, and LIMITATIONS.md has the bounds that this test holds every manifest to. One
// is refused for what it has too many of, for a name and for what is no JSON before
// anything is made of it: with what it takes to read it out of the archive, at most twice
// its bytes and 4 MiB, and 256 KiB. A manifest is small
// in its archive, where it is compressed, so nothing here goes by the size of the archive.
func TestReadMemory(t *testing.T) {
	list := func(n int, form string) string {
		var b strings.Builder
		for i := range n {
			if i > 0 {
				b.WriteString(",")
			}
			if strings.Contains(form, "%") {
				fmt.Fprintf(&b, form, i)
			} else {
				b.WriteString(form)
			}
		}
		return b.String()
	}
	doc := func(complete bool, changed, directories, files string) string {
		return fmt.Sprintf(`{"format":"%s","version":1,"complete":%t,"taken":{"begin":"2026-12-28T10:00:00Z","end":"2026-12-28T10:00:00Z","changed":[%s]},"device":{"netId":"192.0.2.10.1.1"},"directories":[%s],"files":[%s]}`,
			format, complete, changed, directories, files)
	}
	const missing = `{"path":"%x","size":0,"modified":"2026-12-28T10:00:00Z","missing":"x"}`
	long := strings.Repeat("n", 200)
	for name, tt := range map[string]struct {
		text    string
		want    error
		entries int // files, directories and files that changed; below zero: it is refused before it is decoded
	}{
		"files":                 {doc(false, "", "", list(MaxFiles, missing)), nil, MaxFiles},
		"files with nothing":    {doc(false, "", "", list(MaxFiles, "{}")), ErrArchive, MaxFiles},
		"files with long names": {doc(false, "", "", list(MaxFiles, strings.Replace(missing, "%x", long+"%x", 1))), nil, MaxFiles},
		"directories":           {doc(true, "", list(MaxFiles, `"%x"`), ""), nil, MaxFiles},
		"files that changed":    {doc(false, list(maxChanged, `""`), "", ""), nil, maxChanged},
		"all of them":           {doc(false, list(maxChanged, `"%x"`), list(MaxFiles, `"%x"`), list(MaxFiles, missing)), nil, 2*MaxFiles + maxChanged},

		"too many files":                           {doc(false, "", "", list(100*MaxFiles, "{}")), ErrLimit, -1},
		"too many directories":                     {doc(false, "", list(100*MaxFiles, `""`), ""), ErrLimit, -1},
		"too many that changed":                    {doc(false, list(100*MaxFiles, `""`), "", ""), ErrLimit, -1},
		"another name":                             {strings.Replace(doc(false, "", "", list(100*MaxFiles, "{}")), `"files"`, `"Files"`, 1), ErrArchive, -1},
		"too many, and twice":                      {strings.TrimSuffix(doc(false, "", "", ""), "}") + strings.Repeat(`,"files":[`+list(MaxFiles, "{}")+`]`, 100) + `}`, ErrArchive, -1},
		"a number that is too large, and too many": {strings.Replace(doc(false, "", "", list(100*MaxFiles, "{}")), `"version":1`, `"version":1e999`, 1), ErrLimit, -1},
		"no JSON at its end":                       {doc(false, "", "", list(MaxFiles, "{}")) + "]", ErrArchive, -1},
	} {
		b := zipped(t, entry1{manifest, tt.text})
		got := taken{}
		if tt.entries < 0 { // one bound for all that is allocated and for what is in use
			got = summing(b)
		} else {
			got = reading(b)
		}
		if err := got.err; !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
			t.Errorf("%s: %v", name, err)
		}
		size := len(tt.text)
		most, keeps := refusedMemory+min(3*size+64<<10, 2*size+4<<20), 0
		atOnce := most // of a manifest that is refused: no more than all that it takes
		if tt.entries >= 0 {
			most = readMemory + readFactor*size + entryMemory*tt.entries
			atOnce = peakMemory + peakFactor*size + peakEntry*tt.entries
		}
		if got.err == nil {
			keeps = keptFactor*size + keptEntry*tt.entries
		}
		scans, looks := int64(scanFactor*size), int64(lookFactor*len(b)+lookMemory)
		t.Logf("%s: a manifest of %d bytes in an archive of %d: %d bytes allocated of %d (%.0f %%), %d in use at one time of %d (%.0f %%, %d looks), %d kept of %d (%.0f %%), %d bytes of the manifest gone through of %d (%.1f times), %d bytes of the archive read of %d, in %v",
			name, size, len(b), got.Allocated, most, 100*float64(got.Allocated)/float64(most), got.Peak, atOnce, 100*float64(got.Peak)/float64(atOnce), got.Samples,
			got.Kept, keeps, 100*float64(got.Kept)/float64(max(keeps, 1)), got.scanned, scans, float64(got.scanned)/float64(size), got.looked, looks, got.Time)
		if got.Allocated > most {
			t.Errorf("%s: %d bytes allocated for a manifest of %d, and the bound is %d", name, got.Allocated, size, most)
		}
		if got.Peak > atOnce {
			t.Errorf("%s: %d bytes in use at one time for a manifest of %d, and the bound is %d", name, got.Peak, size, atOnce)
		}
		if got.Kept > keeps+refusedMemory {
			t.Errorf("%s: %d bytes kept for a manifest of %d, and the bound is %d", name, got.Kept, size, keeps)
		}
		if got.scanned > scans || got.looked > looks {
			t.Errorf("%s: %d bytes of the manifest gone through and %d of the archive read, and the bounds are %d and %d", name, got.scanned, got.looked, scans, looks)
		}
	}
}

// taken is what reading an archive took: of memory, and of work in steps, which are the
// bytes of the archive that were read, each as often as it was, and the bytes of the
// manifest that were gone through.
type taken struct {
	measure.Taken
	scanned, looked int64
	err             error
}

// counted counts the bytes that are read of a file.
type counted struct {
	of io.ReaderAt
	n  *atomic.Int64
}

func (c counted) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.of.ReadAt(p, off)
	c.n.Add(int64(n))
	return n, err
}

func reading(b []byte) taken { return readingWith(b, measure.Of) }

// summing is reading without the looks at what is in use: all that is allocated is that
// of Read to the byte. It is for an archive that has one bound for both.
func summing(b []byte) taken { return readingWith(b, measure.Sum) }

func readingWith(b []byte, measured func(func() any) measure.Taken) taken {
	var looked atomic.Int64
	out := taken{scanned: -exactjson.Scanned()}
	out.Taken = measured(func() any {
		a, err := Read(counted{bytes.NewReader(b), &looked}, int64(len(b)))
		out.err = err
		return a
	})
	out.scanned += exactjson.Scanned()
	out.looked = looked.Load()
	runtime.KeepAlive(b)
	return out
}

// The bounds of LIMITATIONS.md for the manifest of an archive, in bytes: for all that
// Read allocates for it, and for what an Archive keeps of it.
const (
	refusedMemory = 256 << 10 // and what reading takes: of a manifest that is not decoded
	readMemory    = 512 << 10
	readFactor    = 8 // times the bytes of the manifest
	entryMemory   = 768
	keptFactor    = 2
	keptEntry     = 256
	// What is in use at one time while it is read.
	peakMemory = 512 << 10
	peakFactor = 3
	peakEntry  = 192
	// How many times the bytes of the manifest are gone through at most, and those of
	// the archive read.
	scanFactor = 1
	lookFactor = 2
	lookMemory = 64 << 10
)

// never is a file that fails the test when it is read.
type never struct{ t *testing.T }

func (n never) ReadAt([]byte, int64) (int, error) {
	n.t.Error("it was read")
	return 0, io.EOF
}

// An archive with more bytes, or a directory with more entries or bytes, than an archive
// can have is refused for what the end of the ZIP says and for where its directory
// begins, before the directory is read: that costs the last bytes of the file.
func TestDirectoryIsCountedFirst(t *testing.T) {
	if _, err := Read(never{t}, MaxArchive+1); !errors.Is(err, ErrLimit) {
		t.Error("an archive with a byte too many:", err)
	}
	if _, err := Read(failingAt{}, 100); !errors.Is(err, ErrArchive) || !errors.Is(err, io.ErrClosedPipe) {
		t.Error("a file that cannot be read:", err)
	}
	empty := func(entries int) []byte {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		for i := range entries {
			if _, err := z.CreateHeader(&zip.FileHeader{Name: strconv.Itoa(i), Method: zip.Store}); err != nil {
				t.Fatal(err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	// The end of a ZIP of the older kind counts in 16 bits, and archive/zip reads every
	// entry that follows where the directory begins: 1,000,000 of them here.
	short := func(b []byte) []byte {
		b = bytes.Clone(b)
		end := len(b) - 22
		long := b[end-20-56 : end-20] // the record of ZIP64, which has the numbers
		binary.LittleEndian.PutUint16(b[end+8:], uint16(binary.LittleEndian.Uint64(long[24:])))
		binary.LittleEndian.PutUint16(b[end+10:], uint16(binary.LittleEndian.Uint64(long[32:])))
		binary.LittleEndian.PutUint32(b[end+12:], uint32(binary.LittleEndian.Uint64(long[40:])))
		binary.LittleEndian.PutUint32(b[end+16:], uint32(binary.LittleEndian.Uint64(long[48:])))
		return b
	}
	many := 1 << 20
	if measure.Race { // slower, and as many times more than the limit allows as it takes
		many = 1 << 17
	}
	million := empty(many + 100) // 100, counted in 16 bits
	cut := empty(1)
	cut[len(cut)-2] = 5 // bytes of a comment that is not there
	broken := bytes.Clone(million)
	broken[len(broken)-22-20-56] = 'p'                         // the record of ZIP64 is none
	far, further := bytes.Clone(million), bytes.Clone(million) // the record of ZIP64 is after the end
	binary.LittleEndian.PutUint64(far[len(far)-22-20+8:], 1<<62)
	binary.LittleEndian.PutUint64(further[len(further)-22-20+8:], 1<<63)
	uncounted := short(empty(1<<16 + 10))
	// The record of ZIP64 is in the directory, in the extra field of its first entry: what
	// is after it are entries too. And one that only Go 1.26 looks at.
	inside, begin := bytes.Clone(million), len(million)-22-20-56
	record := bytes.Clone(inside[begin : begin+56])
	at := int(binary.LittleEndian.Uint64(record[48:]))
	binary.LittleEndian.PutUint64(record[24:], 100)
	binary.LittleEndian.PutUint64(record[32:], 100)
	binary.LittleEndian.PutUint64(record[40:], 50)
	first := make([]byte, 46+4+56)
	copy(first, "PK\x01\x02")
	binary.LittleEndian.PutUint16(first[30:], 4+56)
	copy(first[50:], record)
	inside = slices.Concat(inside[:at], first, inside[at:begin], inside[begin+56:])
	binary.LittleEndian.PutUint64(inside[len(inside)-22-20+8:], uint64(at+50))
	// The same, where the record names a place at the end: its length says where to read.
	behind := bytes.Clone(inside)
	binary.LittleEndian.PutUint64(behind[at+50+48:], uint64(len(behind)-22-1))
	odd := short(million)
	binary.LittleEndian.PutUint32(odd[len(odd)-22+12:], 0xFFFF)
	binary.LittleEndian.PutUint32(odd[len(odd)-22+16:], uint32(begin-1000))
	for name, tt := range map[string]struct {
		b    []byte
		want error
	}{
		"as many entries as an archive has":     {empty(MaxFiles + 1), ErrArchive}, // it has no manifest
		"one more":                              {empty(MaxFiles + 2), ErrLimit},
		"a million":                             {million, ErrLimit},
		"a million, counted in 16 bits":         {short(million), ErrLimit},
		"a million behind the end":              {inside, ErrLimit},
		"a million behind a short length":       {behind, ErrLimit},
		"a length that is a mark for some":      {odd, ErrLimit},
		"a comment that is cut":                 {cut, ErrArchive},
		"an end of the newer kind that is none": {broken, ErrArchive},
		"an end of the newer kind far away":     {far, ErrArchive},
		"an end further than a file is long":    {further, ErrLimit},
		// Ten entries by the count, and 65,546 in a directory that is not too long: they
		// are read, and counted then.
		"more entries than the end counts": {uncounted, ErrLimit},
		"no ZIP":                           {make([]byte, 100_000), ErrArchive},
	} {
		got := summing(tt.b) // each case has one bound for all that is allocated and for what is in use
		made, err := got.Allocated, got.err
		t.Logf("%s: an archive of %d bytes: %d bytes allocated, %d in use at one time (%d looks), %d bytes of it read, in %v: %v", name, len(tt.b), made, got.Peak, got.Samples, got.looked, got.Time, err)
		if !errors.Is(err, tt.want) {
			t.Errorf("%s: %v", name, err)
		}
		if name == "more entries than the end counts" {
			if made > 8*maxDirectory || got.Peak > 8*maxDirectory || got.looked > 2*int64(len(tt.b)) {
				t.Errorf("%s: %d bytes allocated, %d in use at one time and %d read, and the directory has %d at most", name, made, got.Peak, got.looked, maxDirectory)
			}
			continue
		}
		if errors.Is(tt.want, ErrLimit) && (made > refusedArchive || got.Peak > refusedArchive || got.looked > refusedArchive) {
			t.Errorf("%s: %d bytes allocated, %d in use at one time and %d read for an archive that is refused for its directory, and the bound of each is %d", name, made, got.Peak, got.looked, refusedArchive)
		}
	}
}

// refusedArchive is what Read allocates at most for an archive that it refuses for its
// size or its directory: the end of the file is looked for in its last 66 KiB.
const refusedArchive = 96 << 10

// failingAt is a file that cannot be read.
type failingAt struct{}

func (failingAt) ReadAt([]byte, int64) (int, error) { return 0, io.ErrClosedPipe }

// The figures of LIMITATIONS.md for an archive with all that its limits allow are those
// of the bounds here.
func TestWorstCaseIsWhatTheDocumentSays(t *testing.T) {
	const size, entries int64 = maxIndex, 2*MaxFiles + maxChanged
	measure.Figures(t, "../LIMITATIONS.md", map[string]string{
		"allocated in all for a manifest":  measure.MiB(readMemory + readFactor*size + entryMemory*entries),
		"in use at one time":               measure.MiB(peakMemory + peakFactor*size + peakEntry*entries),
		"kept":                             measure.MiB(keptFactor*size + keptEntry*entries),
		"a manifest that is not decoded":   measure.MiB(2*size + 4<<20 + refusedMemory),
		"the manifest, gone through":       measure.MiB(scanFactor*size) + " gone through",
		"entries":                          measure.Count(entries) + " entries",
		"an archive that is refused first": measure.Count(refusedArchive>>10) + " KiB",
	})
}
