// SPDX-License-Identifier: MIT

package snapshot

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/client"
	"github.com/otfabric/go-ads/internal/exactjson"
	"github.com/otfabric/go-ads/internal/measure"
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
	got, err := readMost(bytes.NewReader(b))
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
		if got, err := readMost(bytes.NewReader(written(t, s))); err != nil || got.Types.StringEncoding() != types.StringEncoding() {
			t.Error(got, err)
		}
	}
}

// The text of a value is for people, and the bytes are what a snapshot is: a file can
// leave the text out. Write does so for bytes that no type describes, and Read takes a
// file without the text of any value. It is the same snapshot then: nothing differs from
// the one with the texts, and written again it has them. A text that is there is that of
// the bytes, or the file is refused.
func TestValueIsOptionalInAFile(t *testing.T) {
	whole, err := readMost(bytes.NewReader(written(t, example(t))))
	if err != nil {
		t.Fatal(err)
	}
	texts := 0
	bare := change(t, func(c map[string]any) {
		for _, v := range c["variables"].([]any) {
			if _, has := v.(map[string]any)["value"]; has {
				texts++
				delete(v.(map[string]any), "value")
			}
		}
	})
	got, err := readMost(bytes.NewReader(bare))
	if err != nil || texts == 0 {
		t.Fatal(err, texts)
	}
	if !reflect.DeepEqual(got.Variables, whole.Variables) {
		t.Errorf("%+v\nwant %+v", got.Variables, whole.Variables)
	}
	if !reflect.DeepEqual(Diff(whole, got), Diff(whole, whole)) {
		t.Errorf("%+v\nwant %+v", Diff(whole, got), Diff(whole, whole))
	}
	if again := written(t, got); !bytes.Equal(again, written(t, whole)) {
		t.Errorf("written again:\n%s", again)
	}
	// What Write leaves out itself: the text for bytes that no type describes, and for
	// a variable that is missing.
	if texts != 2 || len(whole.Variables) != 4 {
		t.Errorf("%d variables, %d of them with the text of their value", len(whole.Variables), texts)
	}
}

// change writes the example, lets a test change its content, and gives it a right checksum.
func change(t testing.TB, edit func(c map[string]any)) []byte {
	t.Helper()
	return changed(t, written(t, example(t)), edit)
}

// changed is a file with its content changed, and a right checksum.
func changed(t testing.TB, file []byte, edit func(c map[string]any)) []byte {
	t.Helper()
	var f struct {
		Content map[string]any `json:"content"`
	}
	if err := json.Unmarshal(file, &f); err != nil {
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

// withoutTexts is a file without the text of the value of any variable.
func withoutTexts(t testing.TB, file []byte) []byte {
	t.Helper()
	return changed(t, file, func(c map[string]any) {
		for _, v := range c["variables"].([]any) {
			delete(v.(map[string]any), "value")
		}
	})
}

// The bytes of a variable are what a snapshot is, with the text of the value beside them
// or without it: they have the size that the variable says and the size of its type,
// where the table of the file has the type, and a file in which they do not is refused
// in the same way with the text and without it. Bytes of a type that the table does not
// have are checked for the size of the variable alone.
func TestBytesAreCheckedWithoutTheText(t *testing.T) {
	variable := func(c map[string]any, name string) map[string]any {
		for _, v := range c["variables"].([]any) {
			if v := v.(map[string]any); v["name"] == name {
				return v
			}
		}
		t.Fatal(name)
		return nil
	}
	for name, tt := range map[string]struct {
		edit func(c map[string]any)
		want error
	}{
		"as written":                         {func(map[string]any) {}, nil},
		"fewer bytes than the variable says": {func(c map[string]any) { variable(c, "Main.x")["hex"] = "0000f07f" }, ErrFile},
		"more bytes than the variable says":  {func(c map[string]any) { variable(c, "Main.x")["hex"] = "000000000000f07f00" }, ErrFile},
		"no bytes":                           {func(c map[string]any) { variable(c, "Main.x")["hex"] = "" }, ErrFile},
		"no hex":                             {func(c map[string]any) { variable(c, "Main.x")["hex"] = "zz000000000000f0" }, ErrFile},
		"the bytes of a smaller number":      {func(c map[string]any) { v := variable(c, "Main.x"); v["hex"], v["size"] = "0000f07f", 4 }, ErrFile},
		"the bytes of a larger number": {func(c map[string]any) {
			v := variable(c, "Main.x")
			v["hex"], v["size"] = "00000000000000000000f07f", 12
		}, ErrFile},
		"a structure with a byte less": {func(c map[string]any) { v := variable(c, "Main.axis"); v["hex"], v["size"] = v["hex"].(string)[2:], 31 }, ErrFile},
		"a structure with a byte more": {func(c map[string]any) {
			v := variable(c, "Main.axis")
			v["hex"], v["size"] = v["hex"].(string)+"00", 33
		}, ErrFile},
		"another type of the same size":              {func(c map[string]any) { variable(c, "Main.x")["type"] = "ULINT" }, nil},
		"a type that the table does not have":        {func(c map[string]any) { v := variable(c, "Main.odd"); v["hex"], v["size"] = "070809", 3 }, nil},
		"a type that the table does not have, short": {func(c map[string]any) { variable(c, "Main.odd")["hex"] = "07" }, ErrFile},
	} {
		file := changed(t, written(t, example(t)), tt.edit)
		for _, texts := range []bool{true, false} {
			if texts && name == "another type of the same size" {
				continue // the text is that of the other type then, and is refused for that
			}
			if !texts {
				file = withoutTexts(t, file)
			}
			s, err := Read(bytes.NewReader(file))
			if !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
				t.Errorf("%s, with the texts: %t: %v", name, texts, err)
			}
			if err != nil {
				continue
			}
			// What was read is the bytes of the file, and it is written as it was read.
			var c struct {
				Content struct {
					Variables []struct {
						Name, Hex string
					} `json:"variables"`
				} `json:"content"`
			}
			if err := json.Unmarshal(file, &c); err != nil {
				t.Fatal(err)
			}
			for i, v := range c.Content.Variables {
				if got := hex.EncodeToString(s.Variables[i].Data); got != v.Hex || s.Variables[i].Symbol.Name != v.Name {
					t.Errorf("%s, with the texts: %t: %s has the bytes %s, want %s", name, texts, v.Name, got, v.Hex)
				}
			}
			if err := s.Write(io.Discard); err != nil {
				t.Errorf("%s: written again: %v", name, err)
			}
		}
	}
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
		"another size than its type": {func(s *Snapshot) {
			s.Variables[1].Data, s.Variables[1].Symbol.Size = []byte{0, 0, 0xF0, 0x7F}, 4
		}, ErrFile},
		"a structure of another size than its type": {func(s *Snapshot) {
			s.Variables[0].Data, s.Variables[0].Symbol.Size = s.Variables[0].Data[:31], 31
		}, ErrFile},
		"many": {func(s *Snapshot) { s.Variables = make([]Variable, MaxVariables+1) }, ErrLimit},
		"large": {func(s *Snapshot) {
			s.Variables[1].Data, s.Variables[1].Symbol.Size = make([]byte, maxBytes), maxBytes
		}, ErrLimit},
	} {
		s := example(t)
		tt.edit(s)
		if p, err := s.Validate(t.Context(), d, nil); p != nil || !errors.Is(err, tt.want) {
			t.Errorf("Validate, %s: %v", name, err)
		}
		if err := s.Write(io.Discard); !errors.Is(err, tt.want) && name != "no types" { // Write makes a table of none
			t.Errorf("Write, %s: %v", name, err)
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
		if s, err := readMost(strings.NewReader(tt.file)); s != nil || !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, %v", name, s, err)
		}
	}
	for name, l := range map[string]limits{"file": {10, 99, 99, 9999}, "variables": {1 << 20, 3, 99, 9999}, "types": {1 << 20, 99, 5, 9999}, "bytes": {1 << 20, 99, 99, 41}} {
		if s, err := l.read(strings.NewReader(good)); s != nil || !errors.Is(err, ErrLimit) {
			t.Errorf("%s: %v, %v", name, s, err)
		}
	}
	if _, err := readMost(iotest.ErrReader(io.ErrUnexpectedEOF)); !errors.Is(err, io.ErrUnexpectedEOF) {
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
	s = example(t) // a name that is too long for a file
	s.Types = table(t, append(axisTypes(), adscodec.DataType{Name: strings.Repeat("n", maxName+1), Type: "INT", DataType: 2, Size: 2})...)
	if err := s.Write(&b); !errors.Is(err, ErrLimit) || b.Len() > 0 {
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
			s, err := readMost(bytes.NewReader(b))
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
		n := allocated(func() { _, err = readMost(strings.NewReader(text)) })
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

// leaf is an elementary type with one value of it, as bytes and as text.
type leaf struct {
	typ       string
	size, id  int
	hex, text string
}

// leavesFile is valuesFile for an array of a value of an elementary type, in a structure
// with a byte behind it.
func leavesFile(l leaf, elements, variables int) (text string, types, values int) {
	array := fmt.Sprintf("ARRAY [0..%d] OF %s", elements-1, l.typ)
	list := fmt.Sprintf(`{"name":%q,"type":%q,"size":%d,"dataType":%d,"dimensions":[{"Lower":0,"Length":%d}]},`, array, l.typ, elements*l.size, l.id, elements) +
		fmt.Sprintf(`{"name":"TOP","size":%d,"dataType":65,"members":[{"name":"a","type":%q,"size":%d,"dataType":%d},{"name":"b","type":"USINT","size":1,"dataType":17,"offset":%d}]}`,
			elements*l.size+1, array, elements*l.size, l.id, elements*l.size)
	said := `,"value":{"a":[` + strings.TrimSuffix(strings.Repeat(l.text+",", elements), ",") + `],"b":0}`
	one := fmt.Sprintf(`"type":"TOP","indexGroup":0,"indexOffset":0,"size":%d,"dataType":65,"flags":0,"hex":%q%s}`, elements*l.size+1, strings.Repeat(l.hex, elements)+"00", said)
	var vars strings.Builder
	for i := range variables {
		fmt.Fprintf(&vars, `%s{"name":"v%d",%s`, strings.Repeat(",", min(i, 1)), i, one)
	}
	content := fmt.Sprintf(`{"complete":true,%s,"types":[%s],"variables":[%s]}`, valuesHead, list, vars.String())
	return `{"format":"` + format + `","version":1,"sha256":"` + sum(compacted(content)) + `","content":` + content + `}`, 5, variables * len(said)
}

func wholeValue(elements int) func(string) string {
	return func(element string) string {
		return `{"a":[` + strings.TrimSuffix(strings.Repeat(element+",", elements), ",") + `],"b":0}`
	}
}

func TestValuesTakeWorkOfTheirText(t *testing.T) {
	// The files have a quarter of their elements, 0.5 to 6 MB, when the large files are
	// not asked for, and a thirty-second part with the race detector or with coverage, which makes the reading of
	// the whole ones take minutes: the bounds are the same formulas.
	scale := 4
	if measure.Slow() {
		scale = 32
	}
	if os.Getenv("ADS_LARGE_FILES_REQUIRED") != "" {
		scale = 1
	}
	for name, tt := range map[string]struct {
		levels, elements, variables int
		tail                        string
		value                       func(elements int) func(string) string // the text of a value of so many elements
		want                        error
		of                          leaf
	}{
		"numbers of 4 bytes":                  {elements: 200_000, variables: 4, of: leaf{"UDINT", 4, 19, "00010000", "256"}},
		"numbers of 8 bytes":                  {elements: 200_000, variables: 4, of: leaf{"ULINT", 8, 21, "0001000000000000", "256"}},
		"numbers with a fraction":             {elements: 200_000, variables: 4, of: leaf{"LREAL", 8, 5, "000000000000e03f", "0.5"}},
		"texts of a letter":                   {elements: 200_000, variables: 4, of: leaf{"STRING(1)", 2, 30, "6100", `"a"`}},
		"wide texts of a letter":              {elements: 200_000, variables: 4, of: leaf{"WSTRING(1)", 4, 31, "61000000", `"a"`}},
		"texts of two letters":                {elements: 200_000, variables: 4, of: leaf{"STRING(2)", 3, 30, "616200", `"ab"`}},
		"wide texts of two letters":           {elements: 200_000, variables: 4, of: leaf{"WSTRING(2)", 6, 31, "610062000000", `"ab"`}},
		"wide texts of three letters":         {elements: 200_000, variables: 4, of: leaf{"WSTRING(3)", 8, 31, "6100620063000000", `"abc"`}},
		"times":                               {elements: 200_000, variables: 4, of: leaf{"TIME", 4, 19, "01000000", `"1ms"`}},
		"dates":                               {elements: 200_000, variables: 4, of: leaf{"DT", 4, 19, "01000000", `"1970-01-01T00:00:01Z"`}},
		"bytes":                               {0, 500_000, 4, "USINT", wholeValue, nil, leaf{}},
		"structures of a byte":                {1, 400_000, 4, "USINT", wholeValue, nil, leaf{}},
		"the same in many variables":          {1, 4_000, 400, "USINT", wholeValue, nil, leaf{}},
		"structures in structures":            {7, 120_000, 4, "USINT", wholeValue, nil, leaf{}},
		"no text":                             {7, 120_000, 8, "USINT", nil, nil, leaf{}},
		"no text, and no value for the bytes": {7, 120_000, 8, "S0", nil, nil, leaf{}},
		"a text, and no value for the bytes":  {7, 120_000, 2, "S0", wholeValue, ErrFile, leaf{}},
		"a short text for many bytes":         {7, 120_000, 8, "USINT", func(int) func(string) string { return func(string) string { return "0" } }, ErrFile, leaf{}},
		"another text": {1, 400_000, 4, "USINT", func(n int) func(string) string {
			return func(e string) string { return strings.Replace(wholeValue(n)(e), `"b":0`, `"b":1`, 1) }
		}, ErrFile, leaf{}},
	} {
		elements := tt.elements / scale
		var value func(string) string
		if tt.value != nil {
			value = tt.value(elements)
		}
		text, types, values := valuesFile(tt.levels, elements, tt.variables, tt.tail, value)
		if tt.of.typ != "" {
			text, types, values = leavesFile(tt.of, elements, tt.variables)
		}
		got := reading(text)
		if !errors.Is(got.err, tt.want) || (got.err == nil) != (tt.want == nil) {
			t.Errorf("%s: %v", name, got.err)
		}
		size := len(text)
		most := readMemory + readFactor*size + typeMemory*types + variableMemory*tt.variables + valueMemory*values
		keeps := keptMemory + keptFactor*size + keptType*types + keptVariable*tt.variables
		atOnce := peakMemory + peakFactor*size + peakType*types + peakVariable*tt.variables
		work, scans := int64(8*values+64*tt.variables), int64(scanFactor*size)
		t.Logf("%s: a file of %d bytes, %d of them the text of values: %d bytes allocated of %d (%.0f %%, %.2f times the file), %d in use at one time of %d (%.0f %%, %d looks), %d kept of %d, %d parts walked of %d, %d bytes gone through of %d, in %v",
			name, size, values, got.Allocated, most, 100*float64(got.Allocated)/float64(most), float64(got.Allocated)/float64(size), got.Peak, atOnce, 100*float64(got.Peak)/float64(atOnce), got.Samples, got.Kept, keeps, got.parts, work, got.scanned, scans, got.Time)
		if got.Allocated > most || got.Peak > atOnce || got.Kept > keeps || got.parts > work || got.scanned > scans {
			t.Errorf("%s: over a bound: %+v", name, got)
		}
		if got.err != nil || values == 0 {
			continue
		}
		// What the texts alone cost: the same file without them is read, and all that
		// the texts add, with their own bytes in the file, is valueMemory for a byte
		// of text at most.
		bare, _, _ := valuesFile(tt.levels, elements, tt.variables, tt.tail, nil)
		if tt.of.typ != "" {
			bare = strings.ReplaceAll(text, text[strings.Index(text, `,"value":`):strings.Index(text, `},{"name":"v1"`)], "")
			bare = bare[:strings.Index(bare, `"sha256":"`)+10] + sum(compacted(bare[strings.Index(bare, `"content":`)+10:len(bare)-1])) + bare[strings.Index(bare, `","content":`):]
		}
		with, without := summing(text), summing(bare)
		if with.err != nil || without.err != nil || without.parts != 0 {
			t.Fatalf("%s, without the texts: %d parts, %v, %v", name, without.parts, with.err, without.err)
		}
		each := float64(with.Allocated-without.Allocated) / float64(values)
		t.Logf("%s: the texts of the values, %d bytes, add %d bytes to all that is allocated: %.2f for a byte of text", name, values, with.Allocated-without.Allocated, each)
		if each > valueMemory {
			t.Errorf("%s: %.2f bytes allocated for a byte of the text of a value, and the bound is %d", name, each, valueMemory)
		}
	}
}

// taken is what reading a file took: of memory, and of work in steps, which are the
// bytes of JSON that were gone through, each as often as it was, and the parts of values
// that were walked.
type taken struct {
	measure.Taken
	scanned, parts int64
	err            error
}

func reading(text string) taken {
	defer runtime.KeepAlive(text)
	return readingFrom(strings.NewReader(text), measure.Of)
}

// summing is reading without the looks at what is in use: all that is allocated is that
// of Read to the byte. It is for a file that has one bound for both, and for the
// difference between two files.
func summing(text string) taken {
	defer runtime.KeepAlive(text)
	return readingFrom(strings.NewReader(text), measure.Sum)
}

func readingFrom(r io.Reader, measured func(func() any) measure.Taken) taken {
	return readingWithin(most, r, measured)
}

func readingWithin(in limits, r io.Reader, measured func(func() any) measure.Taken) taken {
	out := taken{scanned: -exactjson.Scanned(), parts: -converted.Load()}
	out.Taken = measured(func() any {
		s, err := in.read(r)
		out.err = err
		return s
	})
	out.scanned += exactjson.Scanned()
	out.parts += converted.Load()
	return out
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
	if _, err := readMost(strings.NewReader(good)); err != nil {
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
		n := allocated(func() { _, err = readMost(strings.NewReader(text)) })
		if !errors.Is(err, ErrFile) || errors.Is(err, ErrLimit) {
			t.Errorf("%s: %v", name, err)
		}
		if most := uint64(32*len(text)) + 1<<20; n > most {
			t.Errorf("%s: %d bytes allocated for a file of %d", name, n, len(text))
		}
	}
	// The names inside a value are those of the program, and are not looked at.
	value := file(`{` + head + `,"types":[],"variables":[{"name":"Main.x","type":"INT","indexGroup":1,"indexOffset":0,"size":2,"dataType":2,"flags":0,"value":{"Value":1,"value":2}}]}`)
	if _, err := readMost(strings.NewReader(value)); errors.Is(err, exactjson.ErrName) {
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
	)
	// The files that are decoded have as many of each kind as a file can have. With the
	// race detector or with coverage the limits are a sixteenth, and the bounds the same formulas, unless
	// the large files are asked for: reading them takes minutes there.
	in := most
	if measure.Slow() && os.Getenv("ADS_LARGE_FILES_REQUIRED") == "" {
		in.types, in.variables = MaxTypes/16, MaxVariables/16
	}
	types, variables, small := in.types, in.variables, smallParts*in.types
	long := strings.Repeat("n", maxName-8)
	for name, tt := range map[string]struct {
		text                    string
		want                    error
		types, variables, small int // what the file has of each; below zero: it is refused before it is decoded
	}{
		"types":                          {content(true, list(types, typ), ""), nil, types, 0, 0},
		"types without a name":           {content(true, list(types, "{}"), ""), nil, types, 0, 0},
		"members":                        {content(true, `{"name":"T","size":1,"dataType":65,"members":[`+list(types-1, "{}")+`]}`, ""), nil, types, 0, 0},
		"a member each":                  {content(true, list(types/2, `{"name":"%x","size":1,"dataType":65,"members":[{}]}`), ""), nil, types, 0, 0},
		"members as deep as they can be": {content(true, strings.Repeat(`{"members":[`, maxDepth-1)+list(types-maxDepth, "{}")+strings.Repeat(`]}`, maxDepth-1), ""), ErrFile, types, 0, 0}, // decoded, and no types then: none has a name
		"long names":                     {content(true, list(2000, `{"name":"`+long+`%x","size":1,"dataType":65}`), ""), nil, 2000, 0, 0},
		"values of enumerations": {content(true, `{"name":"T","type":"DINT","size":4,"dataType":3,"enum":[`+list(small/smallParts, `{"value":0}`)+`]}`+
			strings.Repeat(`,{"enum":[`+list(small/smallParts, `{"value":0}`)+`]}`, smallParts-1), ""), nil, smallParts, 0, small},
		"attributes of a type":      {content(true, `{"name":"T","type":"DINT","size":4,"dataType":3,"attributes":[`+list(small, `{}`)+`]}`, ""), nil, 1, 0, small},
		"dimensions":                {content(true, `{"name":"T","type":"DINT","size":4,"dataType":3,"dimensions":[`+list(small, `{}`)+`]}`, ""), ErrFile, 1, 0, small},
		"variables":                 {content(false, "", list(variables, variable)), nil, 0, variables, 0},
		"variables with a value":    {content(true, "", list(variables, value)), nil, 0, variables, 0},
		"variables with nothing":    {content(false, "", list(variables, "{}")), ErrFile, 0, variables, 0},
		"variables with long names": {content(false, "", list(2000, strings.Replace(variable, "%x", long+"%x", 1))), nil, 0, 2000, 0},
		"attributes of a variable":  {content(false, "", strings.Replace(variable, `"missing"`, `"attributes":[`+list(small, `{}`)+`],"missing"`, 1)), nil, 0, 1, small},
		"programs that wrote":       {file(`{"complete":true,` + strings.Replace(head, `"commands":0`, `"commands":0,"changing":[`+list(small, `""`)+`]`, 1) + `,"types":[],"variables":[]}`), nil, 0, 0, small},

		"too many types":      {content(true, list(in.types+1, typ), ""), ErrLimit, -1, 0, 0},
		"too many members":    {content(true, `{"members":[`+list(8*in.types, "{}")+`]}`, ""), ErrLimit, -1, 0, 0},
		"too many variables":  {content(false, "", list(4*in.variables, "{}")), ErrLimit, -1, 0, 0},
		"too many attributes": {content(false, "", `{"attributes":[`+list(2*small, "{}")+`]}`), ErrLimit, -1, 0, 0},
		"too many programs":   {file(`{"complete":true,"taken":{"changing":[` + list(2*small, `""`) + `]},"types":[],"variables":[]}`), ErrLimit, -1, 0, 0},
		"too deep":            {content(true, strings.Repeat(`{"members":[`, maxDepth+1)+list(in.types/2, "{}")+strings.Repeat(`]}`, maxDepth+1), ""), ErrLimit, -1, 0, 0},
		"another name":        {file(`{"complete":false,` + head + `,"types":[],"Variables":[` + list(4*in.variables, "{}") + `]}`), ErrFile, -1, 0, 0},
		"a number that is too large, and too many":    {file(`{"complete":false,"program":{"symbolVersion":1e999},` + head[:strings.Index(head, `,"program"`)] + `,"types":[],"variables":[` + list(4*in.variables, "{}") + `]}`), ErrLimit, -1, 0, 0},
		"a number that is too large":                  {content(false, "", list(variables/2, "{}")+`,{"size":1e999},`+list(variables/2-1, "{}")), ErrFile, 0, variables, 0},
		"no JSON at its end":                          {content(false, "", list(in.variables, "{}")) + "}", ErrFile, -1, 0, 0},
		"arrays in arrays, deeper than a document is": {strings.Repeat("[", 10_001), ErrFile, -1, 0, 0},
		"arrays in arrays in a value":                 {content(false, "", `{"name":"x","type":"X","indexGroup":0,"indexOffset":0,"size":1,"dataType":17,"flags":0,"missing":"x","value":`+strings.Repeat("[", 9_990)+strings.Repeat("]", 9_990)+`}`), ErrFile, 0, 1, 0}, // it is decoded: encoding/json takes memory for the depth
	} {
		got := taken{}
		if tt.types < 0 { // one bound for all that is allocated and for what is in use: the file itself
			got = readingWithin(in, strings.NewReader(tt.text), measure.Sum)
		} else {
			got = readingWithin(in, strings.NewReader(tt.text), measure.Of)
		}
		if err := got.err; !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
			t.Errorf("%s: %v", name, err)
		}
		size := len(tt.text)
		most, keeps, atOnce := size+refusedMemory, 0, size+refusedMemory
		if tt.types >= 0 {
			most = readMemory + readFactor*size + typeMemory*tt.types + variableMemory*tt.variables + partMemory*tt.small
			atOnce = peakMemory + peakFactor*size + peakType*tt.types + peakVariable*tt.variables + peakPart*tt.small
		}
		if got.err == nil {
			keeps = keptMemory + keptFactor*size + keptType*tt.types + keptVariable*tt.variables + keptPart*tt.small
		}
		scans := int64(scanFactor * size)
		t.Logf("%s: a file of %d bytes: %d bytes allocated of %d (%.0f %%), %d in use at one time of %d (%.0f %%, %d looks), %d kept of %d (%.0f %%), %d bytes gone through of %d (%.1f times the file), in %v", name, size,
			got.Allocated, most, 100*float64(got.Allocated)/float64(most), got.Peak, atOnce, 100*float64(got.Peak)/float64(atOnce), got.Samples,
			got.Kept, keeps, 100*float64(got.Kept)/float64(max(keeps, 1)), got.scanned, scans, float64(got.scanned)/float64(size), got.Time)
		if got.Allocated > most {
			t.Errorf("%s: %d bytes allocated for a file of %d, and the bound is %d", name, got.Allocated, size, most)
		}
		if got.Peak > atOnce {
			t.Errorf("%s: %d bytes in use at one time for a file of %d, and the bound is %d", name, got.Peak, size, atOnce)
		}
		if got.Kept > keeps+refusedMemory {
			t.Errorf("%s: %d bytes kept for a file of %d, and the bound is %d", name, got.Kept, size, keeps)
		}
		if got.scanned > scans || got.parts > int64(64*max(tt.variables, 0)+8*size) {
			t.Errorf("%s: %d bytes gone through and %d parts walked for a file of %d, and the bound is %d", name, got.scanned, got.parts, size, scans)
		}
	}
}

// The bounds of LIMITATIONS.md for a file that Read decodes, in bytes: for all that it
// allocates, and for what a Snapshot keeps.
const (
	refusedMemory  = 64 << 10 // and the bytes of the file: of one that is not decoded
	readMemory     = 2 << 20
	readFactor     = 12 // times the bytes of the file
	valueMemory    = 8  // for a byte of the text of a value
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

// feed gives a value to a walker as a conversion does: the members of a structure in the
// order of their names.
func feed(w adscodec.ValueWalker, v any) {
	switch v := v.(type) {
	case map[string]any:
		w.BeginStruct()
		for _, k := range slices.Sorted(maps.Keys(v)) {
			w.Member(k)
			feed(w, v[k])
		}
		w.EndStruct()
	case []any:
		w.BeginArray()
		for _, x := range v {
			feed(w, x)
		}
		w.EndArray()
	default:
		w.Value(v)
	}
}

// The text that matches the parts of a value is what encoding/json writes for the plain
// value, for every kind of value that a conversion gives, with white space where JSON
// may have it, and no other text: not one with a byte changed, a byte less or a byte more.
func TestMatcher(t *testing.T) {
	matches := func(v any, text []byte) bool {
		m := matcher{want: text}
		feed(&m, v)
		return m.matched()
	}
	for _, v := range []any{
		nil, true, int8(-8), int16(-16), int32(-32), int64(-64), uint8(8), uint16(16), uint32(32), uint64(64),
		1.5, 2.5e-9, 1e21, 1e20, 1e-6, 9e-7, -1e-10, 1e100, 0.0, float64(float32(0.1)), math.Inf(1), math.NaN(), float32(1.5), float32(math.Inf(-1)),
		1500 * time.Millisecond, time.Duration(0), time.Unix(1_800_000_000, 0).UTC(),
		"plain", "", "quoted \" and \\", "<&>", "line\nbreak", "\xff no UTF-8", "caf\u00e9", []byte{1, 0xAB}, []byte{},
		[]any{}, []any{uint8(1), "two", []any{nil}}, map[string]any{},
		map[string]any{"b": uint8(1), "a": map[string]any{"z": []any{true, false}, "<": "x"}, "c": []byte{7}},
		[]any{map[string]any{}, map[string]any{"a": []any{}}, []byte{0xFF, 0}, 3.25},
	} {
		want, err := json.Marshal(plain(v))
		if err != nil {
			t.Fatal(err)
		}
		if !matches(v, want) {
			t.Errorf("%#v: not %s", v, want)
		}
		var spaced bytes.Buffer
		if err := json.Indent(&spaced, want, " ", "\t"); err != nil {
			t.Fatal(err)
		}
		if !matches(v, append([]byte(" \n"), append(spaced.Bytes(), ' ', '\r')...)) {
			t.Errorf("%#v: not %s", v, &spaced)
		}
		if matches(v, want[:len(want)-1]) || matches(v, append(bytes.Clone(want), '0')) || matches(v, append([]byte{'1'}, want...)) {
			t.Errorf("%#v: a text of other length than %s", v, want)
		}
		for i := range want {
			other := bytes.Clone(want)
			if other[i]++; matches(v, other) {
				t.Errorf("%#v: %s", v, other)
			}
		}
	}
	if matches(make(chan int), []byte("1")) {
		t.Error("a value that JSON has no form for")
	}
}

// What is in use at one time while a file is read, in bytes: more than what is kept at
// the end, by the bytes of the file and by what is decoded from them before the Snapshot
// is made of it.
const (
	peakMemory   = 2 << 20
	peakFactor   = 4
	peakType     = 1024
	peakVariable = 448
	peakPart     = 160
	// scanFactor is how many times the bytes of a file are gone through at most.
	scanFactor = 8
)

// A file has as many bytes as the limits say at most: one byte more is refused for its
// size, before anything is read of it. Where an address has 32 bits the most is MaxFile32.
func TestFileLimit(t *testing.T) {
	if _, err := readMost(sized{most.file + 1}); !errors.Is(err, ErrLimit) {
		t.Error(err)
	}
	if _, err := Read(sized{DefaultFile + 1}); !errors.Is(err, ErrLimit) {
		t.Error(err)
	}
	if want := map[int]int{32: MaxFile32, 64: MaxFile}[strconv.IntSize]; most.file != want {
		t.Errorf("a file has %d bytes at most, want %d", most.file, want)
	}
	for _, l := range []Limits{{File: -1}, {Variables: -1}, {Types: -1}, {File: most.file + 1}, {Variables: MaxVariables + 1}, {Types: MaxTypes + 1}} {
		if _, err := ReadWithin(sized{1}, l); !errors.Is(err, ErrLimit) { // and nothing is read
			t.Errorf("%+v: %v", l, err)
		}
	}
	if in, err := (Limits{}).within(); err != nil || in != (limits{DefaultFile, DefaultVariables, DefaultTypes, maxBytes}) {
		t.Error(in, err)
	}
	if in, err := (Limits{File: most.file, Variables: MaxVariables, Types: MaxTypes}).within(); err != nil || in != most {
		t.Error(in, err)
	}
}

// sized is a reader that says how many bytes it has, and fails the test of a reader that
// reads them.
type sized struct{ n int }

func (s sized) Len() int                 { return s.n }
func (s sized) Read([]byte) (int, error) { panic("read") }

// The figures of LIMITATIONS.md and of the package for a file with the default limits,
// with the most where an address has 32 bits and with the most are those of the bounds
// that the tests here hold a file to.
func TestWorstCaseIsWhatTheDocumentSays(t *testing.T) {
	// In 64 bits: the figures are more than an int has where an address has 32.
	type of struct{ file, types, variables int64 }
	allocated := func(l of) int64 {
		return readMemory + readFactor*l.file + typeMemory*l.types + variableMemory*l.variables + partMemory*smallParts*l.types
	}
	atOnce := func(l of) int64 {
		return peakMemory + peakFactor*l.file + peakType*l.types + peakVariable*l.variables + peakPart*smallParts*l.types
	}
	keeps := func(l of) int64 {
		return keptMemory + keptFactor*l.file + keptType*l.types + keptVariable*l.variables + keptPart*smallParts*l.types
	}
	usual, narrow, wide := of{DefaultFile, DefaultTypes, DefaultVariables}, of{MaxFile32, MaxTypes, MaxVariables}, of{MaxFile, MaxTypes, MaxVariables}
	figures := map[string]string{
		"the most: allocated in all, without texts of values":     measure.GiB(allocated(wide)),
		"the most: of which for the bytes of the file":            measure.GiB(readFactor * wide.file),
		"the most: allocated in all for a file that is all texts": measure.GiB(allocated(wide) + valueMemory*wide.file),
		"the most: kept": measure.GiB(keeps(wide)),
		"the most: of which for the bytes of the file, kept":     measure.MiB(keptFactor * wide.file),
		"the most: in use at one time":                           measure.GiB(atOnce(wide)),
		"the most: of which for the bytes of the file, in use":   measure.GiB(peakFactor * wide.file),
		"the most: parts converted for a file that is all texts": measure.Count(8*wide.file>>20) + " Mi parts",
		"the most: bytes gone through":                           measure.Count(scanFactor*wide.file>>20) + " Mi bytes gone through",
		"32 bits: allocated in all for a file that is all texts": measure.GiB(allocated(narrow) + valueMemory*narrow.file),
		"32 bits: allocated in all, without texts":               measure.MiB(allocated(narrow)),
		"32 bits: in use at one time":                            measure.MiB(atOnce(narrow)),
		"32 bits: kept":                                          measure.MiB(keeps(narrow)),
		"32 bits: bytes gone through":                            measure.Count(scanFactor*narrow.file>>20) + " Mi bytes gone through",
		"default: allocated in all for a file that is all texts": measure.MiB(allocated(usual) + valueMemory*usual.file),
		"default: allocated in all, without texts":               measure.MiB(allocated(usual)),
		"default: in use at one time":                            measure.MiB(atOnce(usual)),
		"default: of which for the bytes of the file, in use":    measure.MiB(peakFactor * usual.file),
		"default: kept":               measure.MiB(keeps(usual)),
		"default: bytes gone through": measure.Count(scanFactor*usual.file>>20) + " Mi bytes gone through",
	}
	measure.Figures(t, "../LIMITATIONS.md", figures)
	measure.Figures(t, "file.go", map[string]string{ // the comments of the limits
		"default": figures["default: in use at one time"], "32 bits": figures["32 bits: in use at one time"], "the most": figures["the most: in use at one time"],
	})
}

// pieces is a file that is made while it is read, of pieces that each repeat: it takes
// no memory for its bytes, and says how many it has left, as a reader of bytes does.
type pieces struct {
	list []piece
	at   int // in the first piece
	left int
}
type piece struct {
	text string
	n    int // times
}

func (p *pieces) Len() int { return p.left }
func (p *pieces) Read(b []byte) (n int, err error) {
	for n < len(b) && len(p.list) > 0 {
		first := &p.list[0]
		if first.n == 0 || first.text == "" {
			p.list, p.at = p.list[1:], 0
			continue
		}
		m := copy(b[n:], first.text[p.at:])
		n, p.at, p.left = n+m, p.at+m, p.left-m
		if p.at == len(first.text) {
			first.n, p.at = first.n-1, 0
		}
	}
	if len(p.list) == 0 {
		err = io.EOF
	}
	return n, err
}

// nearTheLimit is a file of the kind "bytes" of the test above, as a reader of it:
// variables of elements bytes each, with the text of the value of each.
func nearTheLimit(elements, variables int) (file *pieces, size, values int) {
	array := fmt.Sprintf("ARRAY [0..%d] OF USINT", elements-1)
	types := fmt.Sprintf(`{"name":%q,"type":"USINT","size":%d,"dataType":17,"dimensions":[{"Lower":0,"Length":%d}]},`, array, elements, elements) +
		fmt.Sprintf(`{"name":"TOP","size":%d,"dataType":65,"members":[{"name":"a","type":%q,"size":%d,"dataType":17},{"name":"b","type":"USINT","size":1,"dataType":17,"offset":%d}]}`, elements+1, array, elements, elements)
	content := []piece{{fmt.Sprintf(`{"complete":true,%s,"types":[%s],"variables":[`, valuesHead, types), 1}}
	for i := range variables {
		content = append(content,
			piece{fmt.Sprintf(`%s{"name":"v%d","type":"TOP","indexGroup":0,"indexOffset":0,"size":%d,"dataType":65,"flags":0,"hex":"`, strings.Repeat(",", min(i, 1)), i, elements+1), 1},
			piece{"00", elements + 1}, piece{`","value":{"a":[`, 1}, piece{"0,", elements - 1}, piece{`0],"b":0}}`, 1})
		values += len(`,"value":{"a":[],"b":0}`) + 2*elements - 1
	}
	content = append(content, piece{`]}`, 1})
	file = wrapped(content)
	return file, file.left, values
}

// wrapped is the file of a content that is given in pieces, without white space.
func wrapped(content []piece) *pieces {
	h, n := sha256.New(), 0
	for _, c := range content {
		for range c.n {
			h.Write([]byte(c.text))
		}
		n += c.n * len(c.text)
	}
	head := `{"format":"` + format + `","version":1,"sha256":"` + hex.EncodeToString(h.Sum(nil)) + `","content":`
	return &pieces{list: append(append([]piece{{head, 1}}, content...), piece{"}", 1}), left: len(head) + n + 1}
}

// A file near the limit of a file, with as many bytes of values as a file can have and
// the text of each: what reading it allocates in all, has in use at one time and keeps,
// and its work, are within the bounds of the smaller files, on every platform, also where
// an address has 32 bits. The file has 248 MB and is made while it is read, so the test
// needs the memory of the reading alone, 1 GiB. It runs when ADS_LARGE_FILES_REQUIRED is
// set, and says so when it is not.
func TestReadFileNearTheLimit(t *testing.T) {
	const elements, types = 999_990, 4 // a value has a million parts at most, and all values 64 MiB
	usual, err := Limits{}.within()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name      string
		in        limits
		variables int
		large     bool // it needs the memory of a file of MaxFile bytes
	}{
		{"the default limits", usual, 2, false},
		{"the most where an address has 32 bits", limits{maxFile(32), MaxVariables, MaxTypes, maxBytes}, 8, false},
		{"the most", limits{MaxFile, MaxVariables, MaxTypes, maxBytes}, 62, true},
	} {
		switch required := os.Getenv("ADS_LARGE_FILES_REQUIRED") != ""; {
		case tt.in.file > most.file:
			t.Logf("%s: not on this platform", tt.name)
			continue
		case tt.large && !required:
			t.Logf("%s: not run: set ADS_LARGE_FILES_REQUIRED=1 on a machine with 1 GiB of memory to spare", tt.name)
			continue
		case tt.in.file > DefaultFile && measure.Slow() && !required:
			t.Logf("%s: not run with the race detector or with coverage: set ADS_LARGE_FILES_REQUIRED=1", tt.name)
			continue
		}
		file, size, values := nearTheLimit(elements, tt.variables)
		if size < tt.in.file*9/10 || size > tt.in.file {
			t.Fatalf("%s: a file of %d bytes", tt.name, size)
		}
		got := readingWithin(tt.in, file, measure.Of)
		if got.err != nil {
			t.Fatal(tt.name, got.err)
		}
		bound := readMemory + readFactor*int64(size) + typeMemory*types + variableMemory*int64(tt.variables) + valueMemory*int64(values)
		keeps := keptMemory + keptFactor*int64(size) + keptType*types + keptVariable*int64(tt.variables)
		atOnce := peakMemory + peakFactor*int64(size) + peakType*types + peakVariable*int64(tt.variables)
		work, scans := int64(8*values+64*tt.variables), scanFactor*int64(size)
		t.Logf("near %s: a file of %d bytes, %d of them the text of values: %d bytes allocated of %d, %d in use at one time of %d (%d looks), %d kept of %d, %d parts walked of %d, %d bytes gone through of %d, in %v",
			tt.name, size, values, got.Allocated, bound, got.Peak, atOnce, got.Samples, got.Kept, keeps, got.parts, work, got.scanned, scans, got.Time)
		if int64(got.Allocated) > bound || int64(got.Peak) > atOnce || int64(got.Kept) > keeps || got.parts > work || got.scanned > scans {
			t.Errorf("%s: over a bound: %+v", tt.name, got)
		}
	}
}

// The reader of pieces gives the file that the pieces are, to a reader of any size.
func TestPieces(t *testing.T) {
	file, size, values := nearTheLimit(10, 3)
	b, err := io.ReadAll(iotest.OneByteReader(file))
	if err != nil || len(b) != size || file.Len() != 0 {
		t.Fatal(err, len(b), size, file.Len())
	}
	text, _, said := valuesFile(0, 10, 3, "USINT", wholeValue(10))
	if string(b) != text || values != said {
		t.Errorf("%s\n%s\n%d bytes of values, want %d", b, text, values, said)
	}
	if _, err := readMost(bytes.NewReader(b)); err != nil {
		t.Error(err)
	}
}

// The bytes of a variable are a JSON string of hex digits in a file. They are read where
// they are, and digits that are written with escapes, which a file from another program
// can have, are the same bytes; what is no such string is refused.
func TestHexOfAFile(t *testing.T) {
	for text, want := range map[string][]byte{
		`"0a1B"`:           {0x0a, 0x1b},
		`""`:               {},
		`null`:             nil,
		``:                 nil,
		`"\u0030\u0061ff"`: {0x0a, 0xff},
	} {
		if got, err := fromHex([]byte(text)); err != nil || !bytes.Equal(got, want) || (got == nil) != (want == nil) {
			t.Errorf("%s: % x: %v", text, got, err)
		}
	}
	for _, text := range []string{`"0"`, `"0g"`, `"\u0030"`, `"\u0030g"`, `7`, `[]`, `"`, `"0a`} {
		if got, err := fromHex([]byte(text)); err == nil {
			t.Errorf("%s: % x", text, got)
		}
	}
}

// readMost reads with the most that limits can allow: the tests of the bounds read
// files with as much of everything as a file can have.
func readMost(r io.Reader) (*Snapshot, error) { return most.read(r) }

// A file with all that the default limits allow at once, read with them: as many types as
// they allow, each with as many values of an enumeration as a type can have, as many
// variables, each with bytes and the text of its value, and long names that fill the
// file to its limit. It is held to the bounds with those counts, which are what
// LIMITATIONS.md says that a file with the default limits takes at most.
func TestReadFileWithAllThatTheDefaultLimitsAllow(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"complete":true,` + valuesHead + `,"types":[`)
	values, texts := strings.Repeat(`,{"name":"eState","value":0}`, smallParts)[1:], 0
	for i := range DefaultTypes {
		fmt.Fprintf(&b, `%s{"name":"T_%04x","type":"DINT","size":4,"dataType":3,"enum":[%s]}`, strings.Repeat(",", min(i, 1)), i, values)
	}
	b.WriteString(`],"variables":[`)
	// What is left of the file for the names of the variables, for each of them.
	const variable = `,{"name":"%s%05x","type":"UDINT","indexGroup":16416,"indexOffset":0,"size":4,"dataType":19,"flags":0,"hex":"00010000","value":256}`
	room := (DefaultFile - b.Len() - 200 - DefaultVariables*len(fmt.Sprintf(variable, "", 0))) / DefaultVariables
	long := strings.Repeat("n", room)
	for i := range DefaultVariables {
		b.WriteString(fmt.Sprintf(variable, long, i)[min(i, 1)^1:])
		texts += len(`,"value":256`)
	}
	b.WriteString(`]}`)
	content := b.String()
	text := `{"format":"` + format + `","version":1,"sha256":"` + sum(compacted(content)) + `","content":` + content + `}`
	if size := len(text); size > DefaultFile || size < DefaultFile-DefaultFile/100 {
		t.Fatalf("a file of %d bytes", size)
	}
	usual, err := Limits{}.within()
	if err != nil {
		t.Fatal(err)
	}
	got := readingWithin(usual, strings.NewReader(text), measure.Of)
	runtime.KeepAlive(text)
	if got.err != nil {
		t.Fatal(got.err)
	}
	const size, types, variables, small = DefaultFile, DefaultTypes, DefaultVariables, smallParts * DefaultTypes
	bound := readMemory + readFactor*size + typeMemory*types + variableMemory*variables + partMemory*small + valueMemory*texts
	keeps := keptMemory + keptFactor*size + keptType*types + keptVariable*variables + keptPart*small
	atOnce := peakMemory + peakFactor*size + peakType*types + peakVariable*variables + peakPart*small
	t.Logf("all that the default limits allow: a file of %d bytes: %d bytes allocated of %d (%.0f %%), %d in use at one time of %d (%.0f %%, %d looks), %d kept of %d (%.0f %%), %d parts walked, %d bytes gone through of %d, in %v",
		len(text), got.Allocated, bound, 100*float64(got.Allocated)/float64(bound), got.Peak, atOnce, 100*float64(got.Peak)/float64(atOnce), got.Samples, got.Kept, keeps, 100*float64(got.Kept)/float64(keeps), got.parts, got.scanned, scanFactor*size, got.Time)
	if got.Allocated > bound || got.Peak > atOnce || got.Kept > keeps || got.scanned > scanFactor*size || got.parts > int64(8*texts+64*variables) {
		t.Errorf("over a bound: %+v", got)
	}
}
