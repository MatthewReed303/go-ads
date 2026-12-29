// SPDX-License-Identifier: MIT

package snapshot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/exactjson"
)

func table(t testing.TB, list ...adscodec.DataType) *adscodec.Types {
	t.Helper()
	types, err := adscodec.NewTypes(list, adscodec.TypeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	return types
}

func axisTypes() []adscodec.DataType {
	return []adscodec.DataType{
		{Name: "E_Mode", Type: "INT", DataType: 2, Size: 2, Flags: adscodec.TypeFlagDataType | adscodec.TypeFlagEnum, Enum: []adscodec.EnumValue{{Name: "off", Value: int64(-1)}, {Name: "on", Value: int64(1)}}},
		{Name: "ARRAY [1..2] OF REAL", Type: "REAL", DataType: 4, Size: 8, Dimensions: []adscodec.Dimension{{Lower: 1, Length: 2}}},
		{Name: "ST_Axis", DataType: 65, Size: 32, Members: []adscodec.DataType{
			{Name: "mode", Type: "E_Mode", DataType: 2, Size: 2},
			{Name: "limits", Type: "ARRAY [1..2] OF REAL", DataType: 4, Offset: 4, Size: 8},
			{Name: "name", Type: "STRING(9)", DataType: 30, Offset: 12, Size: 10, Flags: adscodec.TypeFlagAttributes, Attributes: []adscodec.Attribute{{Name: "TcEncoding", Value: "UTF-8"}}},
			{Name: "wait", Type: "TIME", DataType: 19, Offset: 24, Size: 4},
			{Name: "raw", Type: "T_Unknown", DataType: 65, Offset: 28, Size: 4},
		}},
	}
}

func example(t testing.TB) *Snapshot {
	t.Helper()
	types := table(t, axisTypes()...)
	data := make([]byte, 32)
	copy(data, []byte{1, 0, 0, 0, 0, 0, 0xC0, 0x7F, 0, 0, 0x80, 0xFF})
	copy(data[12:], "Pümpe")
	copy(data[24:], []byte{0xDC, 5, 0, 0, 1, 2, 3, 4})
	one := uint32(1)
	return &Snapshot{
		Taken:   Taken{By: "test", Begin: time.Unix(1, 0).UTC(), End: time.Unix(2, 0).UTC(), Commands: 1},
		Device:  Device{Addr: ams.Addr{NetID: ams.NetID{192, 0, 2, 1, 1, 1}, Port: 851}, Name: "PLC", Version: "3.1.4024"},
		Program: Program{SymbolVersion: 3, OnlineChanges: &one},
		Types:   types,
		Variables: []Variable{
			{Symbol: adscodec.Symbol{Name: "Main.axis", Type: "ST_Axis", Group: 0x4040, Offset: 8, Size: 32, DataType: 65, Flags: adscodec.SymbolFlagPersistent}, Data: data},
			{Symbol: adscodec.Symbol{Name: "Main.x", Type: "LREAL", Size: 8, DataType: 5}, Data: []byte{0, 0, 0, 0, 0, 0, 0xF0, 0x7F}},
			{Symbol: adscodec.Symbol{Name: "Main.odd", Type: "T_Unknown", Size: 2, DataType: 65}, Data: []byte{7, 8}},
			{Symbol: adscodec.Symbol{Name: "Main.p", Type: "POINTER TO INT", Size: 8, DataType: 65}, Missing: "an address"},
		},
	}
}

func written(t testing.TB, s *Snapshot) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := s.Write(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestFile(t *testing.T) {
	s := example(t)
	b := written(t, s)
	got, err := Read(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Variables, s.Variables) || !reflect.DeepEqual(got.Types.List(), s.Types.List()) ||
		!reflect.DeepEqual(got.Taken, s.Taken) || got.Device != s.Device || !reflect.DeepEqual(got.Program, s.Program) || got.Complete() {
		t.Errorf("%+v\nwant %+v", got, s)
	}
	if again := written(t, got); !bytes.Equal(again, b) {
		t.Errorf("another file:\n%s\n%s", again, b)
	}
	for _, want := range []string{`"limits": [`, `"NaN"`, `"-Inf"`, `"+Inf"`, `"Pümpe"`, `"1.5s"`, `"hex": "01020304"`, `"complete": false`} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("no %s in\n%s", want, b)
		}
	}
	for _, types := range []*adscodec.Types{s.Types.WithUTF8Strings(), s.Types.WithUnknownStrings()} {
		s.Types = types
		if got, err := Read(bytes.NewReader(written(t, s))); err != nil || got.Types.StringEncoding() != types.StringEncoding() {
			t.Error(got, err)
		}
	}
}

// change writes the example, lets a test change its content, and gives it a right checksum.
func change(t testing.TB, edit func(c map[string]any)) []byte {
	t.Helper()
	var f struct {
		Content map[string]any `json:"content"`
	}
	if err := json.Unmarshal(written(t, example(t)), &f); err != nil {
		t.Fatal(err)
	}
	edit(f.Content)
	content, err := json.Marshal(f.Content)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(fileJSON{Format: format, Version: version, SHA256: sum(content), Content: content})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A snapshot that was made in memory gets the checks of a file, before the device is asked.
func TestMemoryRefused(t *testing.T) {
	d := new(client.Client).Device(plc)
	for name, tt := range map[string]struct {
		edit func(s *Snapshot)
		want error
	}{
		"no types":         {func(s *Snapshot) { s.Types = nil }, ErrFile},
		"no name":          {func(s *Snapshot) { s.Variables[0].Symbol.Name = "" }, ErrFile},
		"twice":            {func(s *Snapshot) { s.Variables[1].Symbol.Name = "MAIN.axis" }, ErrFile},
		"short":            {func(s *Snapshot) { s.Variables[1].Data = []byte{1, 2} }, ErrFile},
		"long":             {func(s *Snapshot) { s.Variables[1].Data = make([]byte, 9) }, ErrFile},
		"no value":         {func(s *Snapshot) { s.Variables[1].Data = nil }, ErrFile},
		"missing and here": {func(s *Snapshot) { s.Variables[0].Missing = "gone" }, ErrFile},
		"many":             {func(s *Snapshot) { s.Variables = make([]Variable, MaxVariables+1) }, ErrLimit},
		"large": {func(s *Snapshot) {
			s.Variables[1].Data, s.Variables[1].Symbol.Size = make([]byte, maxBytes), maxBytes
		}, ErrLimit},
	} {
		s := example(t)
		tt.edit(s)
		if p, err := s.Validate(t.Context(), d, nil); p != nil || !errors.Is(err, tt.want) {
			t.Errorf("Validate, %s: %v", name, err)
		}
		s.Device.Addr = plc
		if r, err := s.Restore(t.Context(), d, RestoreOptions{Backup: NoBackup}); r != nil || !errors.Is(err, tt.want) {
			t.Errorf("Restore, %s: %v", name, err)
		}
	}
	if err := (limits{variables: 9, types: 5, bytes: 99}).check(example(t)); !errors.Is(err, ErrLimit) {
		t.Error(err)
	}
}

func TestFileRefused(t *testing.T) {
	good := string(written(t, example(t)))
	variable := func(c map[string]any, i int) map[string]any { return c["variables"].([]any)[i].(map[string]any) }
	typ := func(c map[string]any, i int) map[string]any { return c["types"].([]any)[i].(map[string]any) }
	for name, tt := range map[string]struct {
		file string
		want error
	}{
		"empty":           {"", ErrFile},
		"cut":             {good[:len(good)/2], ErrFile},
		"more":            {good + "{}", ErrFile},
		"unknown field":   {strings.Replace(good, `"format"`, `"fromat"`, 1), ErrFile},
		"another format":  {strings.Replace(good, format, "x", 1), ErrFile},
		"another version": {strings.Replace(good, `"version": 1`, `"version": 2`, 1), ErrFile},
		"no version":      {strings.Replace(good, `"version": 1`, `"version": "1"`, 1), ErrFile},
		"no array":        {"[" + good + "]", ErrFile},
		"no content":      {`{"format":"` + format + `","version":1}`, ErrFile},
		"changed":         {strings.Replace(good, "Main.x", "Main.y", 1), ErrFile},
		"field":           {string(change(t, func(c map[string]any) { c["more"] = 1 })), ErrFile},
		"address":         {string(change(t, func(c map[string]any) { c["device"].(map[string]any)["address"] = "1.2.3" })), ErrFile},
		"strings":         {string(change(t, func(c map[string]any) { c["strings"] = "EBCDIC" })), ErrFile},
		"complete":        {string(change(t, func(c map[string]any) { c["complete"] = true })), ErrFile},
		"value":           {string(change(t, func(c map[string]any) { variable(c, 1)["value"] = 5 })), ErrFile},
		"a value":         {string(change(t, func(c map[string]any) { variable(c, 2)["value"] = 5 })), ErrFile},
		"bytes":           {string(change(t, func(c map[string]any) { variable(c, 1)["hex"] = "00" })), ErrFile},
		"no bytes":        {string(change(t, func(c map[string]any) { variable(c, 2)["hex"], variable(c, 2)["size"] = "", 0 })), ErrFile},
		"hex":             {string(change(t, func(c map[string]any) { variable(c, 1)["hex"] = "0" })), ErrFile},
		"missing, but":    {string(change(t, func(c map[string]any) { variable(c, 3)["hex"] = "00" })), ErrFile},
		"twice":           {string(change(t, func(c map[string]any) { variable(c, 1)["name"] = "main.AXIS" })), ErrFile},
		"no name":         {string(change(t, func(c map[string]any) { variable(c, 1)["name"] = "" })), ErrFile},
		"enum":            {string(change(t, func(c map[string]any) { typ(c, 0)["enum"].([]any)[0].(map[string]any)["value"] = 1.5 })), ErrFile},
		"types":           {string(change(t, func(c map[string]any) { typ(c, 1)["name"] = "E_Mode" })), ErrFile},
		"type in itself": {string(change(t, func(c map[string]any) {
			typ(c, 2)["members"].([]any)[0].(map[string]any)["type"] = "ST_Axis"
		})), ErrFile},
		"long name": {string(change(t, func(c map[string]any) { typ(c, 1)["name"] = strings.Repeat("x", maxName+1) })), ErrLimit},
		"long member": {string(change(t, func(c map[string]any) {
			typ(c, 2)["members"].([]any)[0].(map[string]any)["name"] = strings.Repeat("x", maxName+1)
		})), ErrLimit},
	} {
		if s, err := Read(strings.NewReader(tt.file)); s != nil || !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, %v", name, s, err)
		}
	}
	for name, l := range map[string]limits{"file": {10, 99, 99, 9999}, "variables": {1 << 20, 3, 99, 9999}, "types": {1 << 20, 99, 5, 9999}, "bytes": {1 << 20, 99, 99, 41}} {
		if s, err := l.read(strings.NewReader(good)); s != nil || !errors.Is(err, ErrLimit) {
			t.Errorf("%s: %v, %v", name, s, err)
		}
	}
	if _, err := Read(iotest.ErrReader(io.ErrUnexpectedEOF)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Error(err)
	}
}

// A snapshot that nobody could read again is not written.
func TestWriteRefused(t *testing.T) {
	s := example(t)
	s.Variables[0].Data = nil
	var b bytes.Buffer
	if err := s.Write(&b); !errors.Is(err, ErrFile) || b.Len() > 0 {
		t.Errorf("%v, %d bytes", err, b.Len())
	}
	s = example(t)
	s.Taken.Begin = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) // JSON has no form for it
	if err := s.Write(&b); !errors.Is(err, ErrFile) || b.Len() > 0 {
		t.Errorf("%v, %d bytes", err, b.Len())
	}
	if err := example(t).Write(failing{}); !errors.Is(err, io.ErrShortWrite) {
		t.Error(err)
	}
}

type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, io.ErrShortWrite }

func TestPlain(t *testing.T) {
	for _, v := range []any{float32(1.5), 2.5, true, "x", int64(math.MinInt64), uint64(math.MaxUint64), time.Unix(5, 0).UTC()} {
		if got := plain(v); got != v {
			t.Errorf("%v became %v", v, got)
		}
	}
	if got := plain(float32(math.Inf(1))); got != "+Inf" {
		t.Error(got)
	}
}

func FuzzRead(f *testing.F) {
	f.Add(string(written(f, example(f))))
	f.Add(`{"format":"` + format + `","version":1,"sha256":"","content":{}}`)
	f.Fuzz(func(t *testing.T, text string) {
		// The checksum would stop nearly every change, so the content is tried too.
		for _, b := range [][]byte{[]byte(text), signed(text)} {
			s, err := Read(bytes.NewReader(b))
			if err != nil {
				continue
			}
			var out bytes.Buffer
			if err := s.Write(&out); err != nil {
				t.Fatalf("read and not written: %v", err)
			}
		}
	})
}

// signed gives a file that a fuzzer changed a right checksum.
func signed(text string) []byte {
	var f fileJSON
	var packed bytes.Buffer
	if json.Unmarshal([]byte(text), &f) != nil || json.Compact(&packed, f.Content) != nil {
		return nil
	}
	f.SHA256 = sum(packed.Bytes())
	b, _ := json.Marshal(f)
	return b
}

// allocated is how many bytes a call allocates.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// What a file has too many of is counted before anything is made of it.
func TestFileCountedFirst(t *testing.T) {
	many := func(n int) string { return strings.TrimSuffix(strings.Repeat("{},", n), ",") }
	file := func(content string) string {
		return string(signed(`{"format":"` + format + `","version":1,"content":` + content + `}`))
	}
	for name, tt := range map[string]struct {
		content string
		want    error
	}{
		"variables":                {`{"variables":[` + many(MaxVariables+1) + `]}`, ErrLimit},
		"types":                    {`{"types":[` + many(MaxTypes+1) + `]}`, ErrLimit},
		"members":                  {`{"types":[{"members":[{"members":[` + many(MaxTypes) + `]}]}]}`, ErrLimit},
		"values of types":          {`{"types":[{"enum":[` + many(smallParts*MaxTypes) + `],"attributes":[` + many(smallParts) + `]}]}`, ErrLimit},
		"attributes":               {`{"variables":[{"attributes":[` + many(smallParts*(MaxTypes+1)) + `]}]}`, ErrLimit},
		"a value is not looked at": {`{"variables":[{"value":{"members":[` + many(MaxTypes+1) + `]}}]}`, ErrFile},
		"no object":                {`[1,[2]]`, ErrFile},
		"deep":                     {strings.Repeat("[", 10_002) + strings.Repeat("]", 10_002), ErrFile},
	} {
		text := file(tt.content)
		var err error
		n := allocated(func() { _, err = Read(strings.NewReader(text)) })
		if !errors.Is(err, tt.want) {
			t.Errorf("%s: %v", name, err)
		}
		if most := uint64(64 * len(text)); errors.Is(tt.want, ErrLimit) && n > most {
			t.Errorf("%s: %d bytes allocated for a file of %d", name, n, len(text))
		}
	}
}

// The values of a file cost what their text has in bytes, whatever its types say that
// its bytes are: a value is converted only for a text, with parts for the bytes of the
// text, once. The parts that were converted are counted, as what the work is in steps.
const valuesHead = `"taken":{"begin":"2026-01-01T00:00:00Z","end":"2026-01-01T00:00:00Z","commands":0},"device":{"address":"192.0.2.10.1.1:851"},"program":{"symbolVersion":0},"strings":"Latin-1"`

// levels structures of one member around a byte, elements of them in an array, and a
// structure around that with a member after it: tail is its type, of which "S0" has
// no room in the bytes, so that no value is that of them.
func valuesFile(levels, elements, variables int, tail string, value func(element string) string) (text string, types, values int) {
	var list []string
	inner, kind, element := "USINT", 17, "0"
	for i := range levels {
		list = append(list, fmt.Sprintf(`{"name":"S%d","size":1,"dataType":65,"members":[{"name":"a","type":%q,"size":1,"dataType":%d}]}`, i, inner, kind))
		inner, kind, element = fmt.Sprintf("S%d", i), 65, `{"a":`+element+`}`
	}
	array := fmt.Sprintf("ARRAY [0..%d] OF %s", elements-1, inner)
	list = append(list, fmt.Sprintf(`{"name":%q,"type":%q,"size":%d,"dataType":%d,"dimensions":[{"Lower":0,"Length":%d}]}`, array, inner, elements, kind, elements))
	list = append(list, fmt.Sprintf(`{"name":"TOP","size":%d,"dataType":65,"members":[{"name":"a","type":%q,"size":%d,"dataType":%d},{"name":"b","type":%q,"size":1,"dataType":17,"offset":%d}]}`,
		elements+1, array, elements, kind, tail, elements))
	said := ""
	if value != nil {
		said = `,"value":` + value(element)
	}
	one := fmt.Sprintf(`"type":"TOP","indexGroup":0,"indexOffset":0,"size":%d,"dataType":65,"flags":0,"hex":%q%s}`, elements+1, strings.Repeat("00", elements+1), said)
	var vars strings.Builder
	for i := range variables {
		fmt.Fprintf(&vars, `%s{"name":"v%d",%s`, strings.Repeat(",", min(i, 1)), i, one)
	}
	content := fmt.Sprintf(`{"complete":true,%s,"types":[%s],"variables":[%s]}`, valuesHead, strings.Join(list, ","), vars.String())
	return `{"format":"` + format + `","version":1,"sha256":"` + sum(compacted(content)) + `","content":` + content + `}`, levels + 4, variables * len(said)
}
func wholeValue(elements int) func(string) string {
	return func(element string) string {
		return `{"a":[` + strings.TrimSuffix(strings.Repeat(element+",", elements), ",") + `],"b":0}`
	}
}

func TestValuesTakeWorkOfTheirText(t *testing.T) {
	for name, tt := range map[string]struct {
		levels, elements, variables int
		tail                        string
		value                       func(string) string
		want                        error
	}{
		"bytes":                               {0, 500_000, 4, "USINT", wholeValue(500_000), nil},
		"structures of a byte":                {1, 400_000, 4, "USINT", wholeValue(400_000), nil},
		"the same in many variables":          {1, 4_000, 400, "USINT", wholeValue(4_000), nil},
		"structures in structures":            {7, 120_000, 4, "USINT", wholeValue(120_000), nil},
		"no text":                             {7, 120_000, 8, "USINT", nil, nil},
		"no text, and no value for the bytes": {7, 120_000, 8, "S0", nil, nil},
		"a text, and no value for the bytes":  {7, 120_000, 2, "S0", wholeValue(120_000), ErrFile},
		"a short text for many bytes":         {7, 120_000, 8, "USINT", func(string) string { return "0" }, ErrFile},
		"another text":                        {1, 400_000, 4, "USINT", func(e string) string { return strings.Replace(wholeValue(400_000)(e), `"b":0`, `"b":1`, 1) }, ErrFile},
	} {
		text, types, values := valuesFile(tt.levels, tt.elements, tt.variables, tt.tail, tt.value)
		var before, after, later runtime.MemStats
		r := strings.NewReader(text)
		runtime.GC()
		runtime.ReadMemStats(&before)
		steps := converted.Load()
		var s *Snapshot
		var err error
		peak := inUse(func() { s, err = Read(r) })
		steps = converted.Load() - steps
		runtime.ReadMemStats(&after)
		runtime.GC()
		runtime.ReadMemStats(&later)
		if !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
			t.Errorf("%s: %v", name, err)
		}
		size := len(text)
		made, kept := int(after.TotalAlloc-before.TotalAlloc), max(int(later.HeapAlloc)-int(before.HeapAlloc), 0)
		most := readMemory + readFactor*size + typeMemory*types + variableMemory*tt.variables + valueMemory*values
		keeps := keptMemory + keptFactor*size + keptType*types + keptVariable*tt.variables
		work := int64(8*values + 64*tt.variables)
		atOnce := keeps + peakFactor*size + partInUse*min(maxParts, 8*values/tt.variables+64)
		t.Logf("%s: a file of %d bytes, %d of them the text of values: %d bytes allocated of %d (%.0f %%, %.1f for a byte of text), %d in use at one time of %d (%.0f %%), %d kept of %d, %d parts converted of %d",
			name, size, values, made, most, 100*float64(made)/float64(most), float64(made-readFactor*size)/float64(max(values, 1)), peak, atOnce, 100*float64(peak)/float64(atOnce), kept, keeps, steps, work)
		if peak > atOnce {
			t.Errorf("%s: %d bytes in use at one time for a file of %d, and the bound is %d", name, peak, size, atOnce)
		}
		if made > most || kept > keeps || steps > work {
			t.Errorf("%s: %d bytes allocated, %d kept and %d parts converted for a file of %d with %d of text: the bounds are %d, %d and %d", name, made, kept, steps, size, values, most, keeps, work)
		}
		runtime.KeepAlive(s)
		runtime.KeepAlive(text)
	}
}

// encoding/json takes the name of a member in any case and any number of times. A file
// has each name as it is written here, and once: what is counted is what is decoded.
func TestNamesAreExact(t *testing.T) {
	many := func(n int) string { return strings.TrimSuffix(strings.Repeat("{},", n), ",") }
	const head = `"complete":true,"taken":{"begin":"2026-01-01T00:00:00Z","end":"2026-01-01T00:00:00Z","commands":0},"device":{"address":"192.0.2.10.1.1:851"},"program":{"symbolVersion":0},"strings":"Latin-1"`
	file := func(content string) string {
		return `{"format":"` + format + `","version":1,"sha256":"` + sum(compacted(content)) + `","content":` + content + `}`
	}
	good := file(`{` + head + `,"types":[],"variables":[]}`)
	if _, err := Read(strings.NewReader(good)); err != nil {
		t.Fatal(err)
	}
	over := 2 * MaxVariables
	for name, text := range map[string]string{
		"Variables":       file(`{` + head + `,"types":[],"Variables":[` + many(over) + `]}`),
		"VARIABLES":       file(`{` + head + `,"types":[],"VARIABLES":[` + many(over) + `]}`),
		"a folded letter": file(`{` + head + `,"types":[],"variable` + "\u017f" + `":[` + many(over) + `]}`),
		"Types":           file(`{` + head + `,"Types":[{"name":"T","size":1,"dataType":65,"members":[` + many(over) + `]}],"variables":[]}`),
		"Members":         file(`{` + head + `,"types":[{"name":"T","size":1,"dataType":65,"Members":[` + many(over) + `]}],"variables":[]}`),
		"Enum":            file(`{` + head + `,"types":[{"name":"T","size":1,"dataType":65,"ENUM":[` + many(over) + `]}],"variables":[]}`),
		"Attributes":      file(`{` + head + `,"types":[],"variables":[{"Attributes":[` + many(over) + `]}]}`),
		"twice":           file(`{` + head + `,"types":[]` + strings.Repeat(`,"variables":[`+many(MaxVariables/2)+`]`, 4) + `}`),
		"twice in a type": file(`{` + head + `,"types":[{"name":"T","name":"U","size":1,"dataType":65}],"variables":[]}`),
		"twice in a file": strings.Replace(good, `"version":1`, `"version":1,"version":1`, 1),
		"Content":         strings.Replace(good, `"content"`, `"Content"`, 1),
		"Format":          strings.Replace(good, `"format"`, `"FORMAT"`, 1),
		"unknown":         file(`{` + head + `,"types":[],"variables":[],"more":[` + many(over) + `]}`),
	} {
		var err error
		n := allocated(func() { _, err = Read(strings.NewReader(text)) })
		if !errors.Is(err, ErrFile) || errors.Is(err, ErrLimit) {
			t.Errorf("%s: %v", name, err)
		}
		if most := uint64(32*len(text)) + 1<<20; n > most {
			t.Errorf("%s: %d bytes allocated for a file of %d", name, n, len(text))
		}
	}
	// The names inside a value are those of the program, and are not looked at.
	value := file(`{` + head + `,"types":[],"variables":[{"name":"Main.x","type":"INT","indexGroup":1,"indexOffset":0,"size":2,"dataType":2,"flags":0,"value":{"Value":1,"value":2}}]}`)
	if _, err := Read(strings.NewReader(value)); errors.Is(err, exactjson.ErrName) {
		t.Error(err)
	}
}

// What Read takes of memory goes by the bytes of a file and by what it has in number,
// and LIMITATIONS.md has the bounds that this test holds every file to. A file is
// refused for what it has too many of, for a name and for what is no JSON with its
// bytes and 64 KiB allocated: before anything is made of it. The shapes here are the
// ones that take the most for their bytes: what a file can have at most, each as short
// as it can be written.
func TestReadMemory(t *testing.T) {
	const head = `"taken":{"begin":"2026-01-01T00:00:00Z","end":"2026-01-01T00:00:00Z","commands":0},"device":{"address":"192.0.2.10.1.1:851"},"program":{"symbolVersion":0},"strings":"Latin-1"`
	file := func(content string) string {
		return `{"format":"` + format + `","version":1,"sha256":"` + sum(compacted(content)) + `","content":` + content + `}`
	}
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
	content := func(complete bool, types, variables string) string {
		return file(fmt.Sprintf(`{"complete":%t,%s,"types":[%s],"variables":[%s]}`, complete, head, types, variables))
	}
	const (
		variable = `{"name":"%x","type":"X","indexGroup":0,"indexOffset":0,"size":1,"dataType":17,"flags":0,"missing":"x"}`
		value    = `{"name":"%x","type":"BYTE","indexGroup":0,"indexOffset":0,"size":1,"dataType":17,"flags":0,"hex":"07","value":7}`
		typ      = `{"name":"%x","size":1,"dataType":65}`
		parts    = smallParts * MaxTypes
	)
	long := strings.Repeat("n", maxName-8)
	for name, tt := range map[string]struct {
		text                    string
		want                    error
		types, variables, small int // what the file has of each; below zero: it is refused before it is decoded
	}{
		"types":                {content(true, list(MaxTypes, typ), ""), nil, MaxTypes, 0, 0},
		"types without a name": {content(true, list(MaxTypes, "{}"), ""), nil, MaxTypes, 0, 0},
		"members":              {content(true, `{"name":"T","size":1,"dataType":65,"members":[`+list(MaxTypes-1, "{}")+`]}`, ""), nil, MaxTypes, 0, 0},
		"a member each":        {content(true, list(MaxTypes/2, `{"name":"%x","size":1,"dataType":65,"members":[{}]}`), ""), nil, MaxTypes, 0, 0},
		"long names":           {content(true, list(2000, `{"name":"`+long+`%x","size":1,"dataType":65}`), ""), nil, 2000, 0, 0},
		"values of enumerations": {content(true, `{"name":"T","type":"DINT","size":4,"dataType":3,"enum":[`+list(MaxTypes, `{"value":0}`)+`]}`+
			strings.Repeat(`,{"enum":[`+list(MaxTypes, `{"value":0}`)+`]}`, smallParts-1), ""), nil, smallParts, 0, parts},
		"attributes of a type":      {content(true, `{"name":"T","type":"DINT","size":4,"dataType":3,"attributes":[`+list(parts, `{}`)+`]}`, ""), nil, 1, 0, parts},
		"dimensions":                {content(true, `{"name":"T","type":"DINT","size":4,"dataType":3,"dimensions":[`+list(parts, `{}`)+`]}`, ""), ErrFile, 1, 0, parts},
		"variables":                 {content(false, "", list(MaxVariables, variable)), nil, 0, MaxVariables, 0},
		"variables with a value":    {content(true, "", list(MaxVariables, value)), nil, 0, MaxVariables, 0},
		"variables with nothing":    {content(false, "", list(MaxVariables, "{}")), ErrFile, 0, MaxVariables, 0},
		"variables with long names": {content(false, "", list(2000, strings.Replace(variable, "%x", long+"%x", 1))), nil, 0, 2000, 0},
		"attributes of a variable":  {content(false, "", strings.Replace(variable, `"missing"`, `"attributes":[`+list(parts, `{}`)+`],"missing"`, 1)), nil, 0, 1, parts},
		"programs that wrote":       {file(`{"complete":true,` + strings.Replace(head, `"commands":0`, `"commands":0,"changing":[`+list(parts, `""`)+`]`, 1) + `,"types":[],"variables":[]}`), nil, 0, 0, parts},

		"too many types":      {content(true, list(MaxTypes+1, typ), ""), ErrLimit, -1, 0, 0},
		"too many members":    {content(true, `{"members":[`+list(8*MaxTypes, "{}")+`]}`, ""), ErrLimit, -1, 0, 0},
		"too many variables":  {content(false, "", list(4*MaxVariables, "{}")), ErrLimit, -1, 0, 0},
		"too many attributes": {content(false, "", `{"attributes":[`+list(2*parts, "{}")+`]}`), ErrLimit, -1, 0, 0},
		"too many programs":   {file(`{"complete":true,"taken":{"changing":[` + list(2*parts, `""`) + `]},"types":[],"variables":[]}`), ErrLimit, -1, 0, 0},
		"too deep":            {content(true, strings.Repeat(`{"members":[`, maxDepth+1)+list(MaxTypes/2, "{}")+strings.Repeat(`]}`, maxDepth+1), ""), ErrLimit, -1, 0, 0},
		"another name":        {file(`{"complete":false,` + head + `,"types":[],"Variables":[` + list(4*MaxVariables, "{}") + `]}`), ErrFile, -1, 0, 0},
		"a number that is too large, and too many":    {file(`{"complete":false,"program":{"symbolVersion":1e999},` + head[:strings.Index(head, `,"program"`)] + `,"types":[],"variables":[` + list(4*MaxVariables, "{}") + `]}`), ErrLimit, -1, 0, 0},
		"a number that is too large":                  {content(false, "", list(MaxVariables/2, "{}")+`,{"size":1e999},`+list(MaxVariables/2-1, "{}")), ErrFile, 0, MaxVariables, 0},
		"no JSON at its end":                          {content(false, "", list(MaxVariables, "{}")) + "}", ErrFile, -1, 0, 0},
		"arrays in arrays, deeper than a document is": {strings.Repeat("[", 10_001), ErrFile, -1, 0, 0},
		"arrays in arrays in a value":                 {content(false, "", `{"name":"x","type":"X","indexGroup":0,"indexOffset":0,"size":1,"dataType":17,"flags":0,"missing":"x","value":`+strings.Repeat("[", 9_990)+strings.Repeat("]", 9_990)+`}`), ErrFile, 0, 1, 0}, // it is decoded: encoding/json takes memory for the depth
	} {
		var before, after, later runtime.MemStats
		r := strings.NewReader(tt.text)
		runtime.GC()
		runtime.ReadMemStats(&before)
		s, err := Read(r)
		runtime.ReadMemStats(&after)
		runtime.GC()
		runtime.ReadMemStats(&later)
		if !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
			t.Errorf("%s: %v", name, err)
		}
		size := len(tt.text)
		made, kept := int(after.TotalAlloc-before.TotalAlloc), max(int(later.HeapAlloc)-int(before.HeapAlloc), 0)
		most, keeps := size+refusedMemory, 0
		if tt.types >= 0 {
			most = readMemory + readFactor*size + typeMemory*tt.types + variableMemory*tt.variables + partMemory*tt.small
		}
		if err == nil {
			keeps = keptMemory + keptFactor*size + keptType*tt.types + keptVariable*tt.variables + keptPart*tt.small
		}
		t.Logf("%s: a file of %d bytes: %d bytes allocated of %d (%.0f %%), %d kept of %d (%.0f %%)", name, size, made, most, 100*float64(made)/float64(most), kept, keeps, 100*float64(kept)/float64(max(keeps, 1)))
		if made > most {
			t.Errorf("%s: %d bytes allocated for a file of %d, and the bound is %d", name, made, size, most)
		}
		if kept > keeps+refusedMemory {
			t.Errorf("%s: %d bytes kept for a file of %d, and the bound is %d", name, kept, size, keeps)
		}
		runtime.KeepAlive(s)
	}
}

// The bounds of LIMITATIONS.md for a file that Read decodes, in bytes: for all that it
// allocates, and for what a Snapshot keeps.
const (
	refusedMemory  = 64 << 10 // and the bytes of the file: of one that is not decoded
	readMemory     = 2 << 20
	readFactor     = 12 // times the bytes of the file
	valueMemory    = 64 // for a byte of the text of a value
	typeMemory     = 1536
	variableMemory = 512
	partMemory     = 192
	keptMemory     = 1 << 20
	keptFactor     = 3
	keptType       = 512
	keptVariable   = 256
	keptPart       = 128
)

func compacted(content string) []byte {
	var out bytes.Buffer
	_ = json.Compact(&out, []byte(content))
	return out.Bytes()
}

// What appendValue writes is what encoding/json writes for the plain value, for every
// kind of value that a conversion gives, and it stops at the bytes that it may write.
func TestAppendValue(t *testing.T) {
	for _, v := range []any{
		nil, true, int8(-8), int16(-16), int32(-32), int64(-64), uint8(8), uint16(16), uint32(32), uint64(64),
		float32(1.5), 2.5e-9, float32(math.Inf(1)), math.NaN(), 1500 * time.Millisecond, time.Unix(1_800_000_000, 0).UTC(),
		"plain", "", "quoted \" and \\", "<&>", "line\nbreak", "\xff no UTF-8", "caf\u00e9", []byte{1, 0xAB}, []byte{},
		[]any{}, []any{uint8(1), "two", []any{nil}}, map[string]any{},
		map[string]any{"b": uint8(1), "a": map[string]any{"z": []any{true, false}, "<": "x"}, "c": []byte{7}},
	} {
		want, err := json.Marshal(plain(v))
		if err != nil {
			t.Fatal(err)
		}
		got, ok := appendValue(nil, v, len(want))
		if !ok || !bytes.Equal(got, want) {
			t.Errorf("%#v: %s, %v: want %s", v, got, ok, want)
		}
		if len(want) > 4 {
			if got, ok := appendValue(nil, v, 1); ok && len(got) <= len(want) {
				switch v.(type) {
				case map[string]any, []any, []byte:
					t.Errorf("%#v: all of it with room for one byte: %s", v, got)
				}
			}
		}
	}
	if _, ok := appendValue(nil, make(chan int), 100); ok {
		t.Error("a value that JSON has no form for")
	}
	if _, ok := appendValue([]byte("12"), true, 1); ok {
		t.Error("more than it may write")
	}
}

// peakFactor is how many times the bytes of a file are in use at one time while it is
// read, beyond what the Snapshot keeps at the end: the bytes themselves, and what is
// decoded of them before it is checked.
const peakFactor = 8

// And a value that is compared with its text is in use while it is: partInUse bytes for
// each of its parts, of which it has eight for a byte of its text and maxParts at most,
// the limit of package adscodec for one value. That is 366 MiB for the largest value.
const (
	partInUse = 384
	maxParts  = 1_000_000
)

// inUse runs f, and returns the most memory that was in use at one time while it ran,
// beyond what was in use before: another goroutine collects and looks every 50
// milliseconds, so it is what was reachable then, and no garbage.
func inUse(f func()) int {
	var before runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	stop, done := make(chan struct{}), make(chan uint64)
	go func() {
		var most uint64
		var now runtime.MemStats
		for {
			select {
			case <-stop:
				done <- most
				return
			default:
			}
			runtime.GC()
			runtime.ReadMemStats(&now)
			most = max(most, now.HeapAlloc)
			time.Sleep(50 * time.Millisecond)
		}
	}()
	f()
	close(stop)
	return max(int(<-done)-int(before.HeapAlloc), 0)
}

// A file has MaxFile bytes at most, and an eighth of that where an address has 32 bits:
// one byte more is refused for its size, before anything is read of it.
func TestFileLimitOfThePlatform(t *testing.T) {
	want := MaxFile
	if strconv.IntSize == 32 {
		want = MaxFile / 8
	}
	if most.file != want {
		t.Fatalf("a file has %d bytes at most, want %d", most.file, want)
	}
	if _, err := Read(sized{most.file + 1}); !errors.Is(err, ErrLimit) {
		t.Error(err)
	}
}

// sized is a reader that says how many bytes it has, and fails the test of a reader that
// reads them.
type sized struct{ n int }

func (s sized) Len() int                 { return s.n }
func (s sized) Read([]byte) (int, error) { panic("read") }

// The figures of LIMITATIONS.md for a file with the limits of a file are those of the
// bounds that the tests here hold a file to.
func TestWorstCaseIsWhatTheDocumentSays(t *testing.T) {
	doc, err := os.ReadFile("../LIMITATIONS.md")
	if err != nil {
		t.Fatal(err)
	}
	// In 64 bits: the figures are more than an int has where an address has 32.
	const file, small int64 = MaxFile, smallParts * MaxTypes
	plain := readMemory + readFactor*file + typeMemory*MaxTypes + variableMemory*MaxVariables + partMemory*small
	kept := keptMemory + keptFactor*file + keptType*MaxTypes + keptVariable*MaxVariables + keptPart*small
	gib := func(n int64) string { return strconv.FormatFloat(float64(n)/(1<<30), 'f', 2, 64) + " GiB" }
	mib := func(n int64, unit string) string { return strconv.FormatInt(n>>20, 10) + unit }
	for what, figure := range map[string]string{
		"allocated in all, without texts of values":     gib(plain),
		"of which for the bytes of the file":            gib(readFactor * file),
		"allocated in all for a file that is all texts": gib(plain + valueMemory*file),
		"kept": gib(kept),
		"of which for the bytes of the file, kept":         mib(keptFactor*file, " MiB"),
		"in use at one time":                               gib(kept + peakFactor*file + partInUse*maxParts),
		"in use at one time for the largest value":         mib(partInUse*maxParts, " MiB"),
		"parts converted for a file that is all texts":     mib(8*file, " Mi parts"),
		"the limit of a file where an address has 32 bits": mib(file/8, " MiB"),
	} {
		if !bytes.Contains(doc, []byte(figure)) {
			t.Errorf("%s: LIMITATIONS.md does not have %q", what, figure)
		}
	}
}

// A file near the limit of a file, with as many bytes of values as a file can have and
// the text of each: what reading it allocates in all, has in use at one time and keeps,
// and its work, are within the bounds of the smaller files. It makes a file of 250 MB
// and needs 4 GiB of memory, so it runs when ADS_LARGE_FILES_REQUIRED is set, and says
// so when it is not. Where an address has 32 bits such a file is refused for its size.
func TestReadFileNearTheLimit(t *testing.T) {
	if os.Getenv("ADS_LARGE_FILES_REQUIRED") == "" {
		t.Skip("not run: set ADS_LARGE_FILES_REQUIRED=1 on a machine with 4 GiB of memory to spare")
	}
	if strconv.IntSize == 32 {
		if _, err := Read(sized{MaxFile}); !errors.Is(err, ErrLimit) {
			t.Fatal(err)
		}
		return
	}
	const elements, variables = 999_990, 62 // a value has a million parts at most, and all values 64 MiB
	text, types, values := valuesFile(0, elements, variables, "USINT", wholeValue(elements))
	if len(text) < MaxFile*9/10 || len(text) > MaxFile {
		t.Fatalf("a file of %d bytes", len(text))
	}
	var before, after, later runtime.MemStats
	r := strings.NewReader(text)
	runtime.GC()
	runtime.ReadMemStats(&before)
	steps, start := converted.Load(), time.Now()
	var s *Snapshot
	var err error
	peak := inUse(func() { s, err = Read(r) })
	took := time.Since(start)
	steps = converted.Load() - steps
	runtime.ReadMemStats(&after)
	runtime.GC()
	runtime.ReadMemStats(&later)
	if err != nil {
		t.Fatal(err)
	}
	size := len(text)
	made, kept := int(after.TotalAlloc-before.TotalAlloc), max(int(later.HeapAlloc)-int(before.HeapAlloc), 0)
	most := readMemory + readFactor*size + typeMemory*types + variableMemory*variables + valueMemory*values
	keeps := keptMemory + keptFactor*size + keptType*types + keptVariable*variables
	atOnce := keeps + peakFactor*size + partInUse*min(maxParts, 8*values/variables+64)
	work := int64(8*values + 64*variables)
	t.Logf("a file of %d bytes, %d of them the text of values: %d bytes allocated of %d, %d in use at one time of %d, %d kept of %d, %d parts converted of %d, in %v",
		size, values, made, most, peak, atOnce, kept, keeps, steps, work, took)
	if made > most || peak > atOnce || kept > keeps || steps > work {
		t.Errorf("over a bound")
	}
	runtime.KeepAlive(s)
	runtime.KeepAlive(text)
}
