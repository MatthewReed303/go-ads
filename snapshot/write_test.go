// SPDX-License-Identifier: MIT

package snapshot

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/internal/measure"
)

// plainly is the file as encoding/json makes it of the whole snapshot at once.
func plainly(t *testing.T, s *Snapshot) []byte {
	t.Helper()
	c := contentJSON{
		Complete: s.Complete(), Program: s.Program, Strings: s.Types.StringEncoding(),
		Taken:  takenJSON{s.Taken.By, s.Taken.Begin, s.Taken.End, s.Taken.Commands, s.Taken.Changing},
		Device: deviceJSON{s.Device.Addr.String(), s.Device.Name, s.Device.Version},
	}
	for _, t := range s.Types.List() {
		c.Types = append(c.Types, toType(t))
	}
	for _, v := range s.Variables {
		y := v.Symbol
		out := variableJSON{Name: y.Name, Type: y.Type, Group: y.Group, Offset: y.Offset, Size: y.Size, DataType: y.DataType,
			Flags: y.Flags &^ undescribed, Attributes: toAttributes(y.Attributes), Hex: hex.EncodeToString(v.Data), Missing: v.Missing}
		if value, err := s.Types.DecodeSymbol(y, v.Data); err == nil && v.Missing == "" {
			out.Value, _ = json.Marshal(plain(value)) // nil for a value without a form
		}
		c.Variables = append(c.Variables, out)
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	b, err = json.MarshalIndent(fileJSON{Format: format, Version: version, SHA256: sum(b), Content: b}, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

// The file is made part by part, and is the one that encoding/json makes of everything.
func TestWriteIsPlain(t *testing.T) {
	types := func(more ...adscodec.DataType) *adscodec.Types {
		return table(t, append(axisTypes(), more...)...)
	}
	odd := example(t)
	odd.Taken.By, odd.Taken.Changing = "a \"name\" with \\ and <&>, caf\u00e9", []string{"Main.x", "", "{[,:]}"}
	odd.Device.Name = "\xff"
	odd.Variables[1].Symbol.Attributes = []adscodec.Attribute{{Name: "a", Value: "{\"b\":[1, 2]}\\"}, {Name: "c"}}
	odd.Variables[2].Symbol.Attributes = []adscodec.Attribute{}
	odd.Variables[3].Missing = "\"\\\""

	none := example(t)
	none.Variables = nil
	empty := &Snapshot{Taken: none.Taken, Device: none.Device, Types: types()}

	lists := example(t)
	lists.Types = types(
		adscodec.DataType{Name: "T_List", Type: "INT", DataType: 2, Size: 12, Dimensions: []adscodec.Dimension{{Length: 2}, {Lower: -1, Length: 3}}},
		adscodec.DataType{Name: "T_Bytes", Type: "BYTE", DataType: 17, Size: 3, Dimensions: []adscodec.Dimension{{Length: 3}}},
		adscodec.DataType{Name: "T_Axes", Type: "ST_Axis", DataType: 65, Size: 64, Dimensions: []adscodec.Dimension{{Length: 2}}},
		adscodec.DataType{Name: "T_Nothing", DataType: 65, Size: 4},
		// The second member is no value: what the first gave is not in the file.
		adscodec.DataType{Name: "T_Half", DataType: 65, Size: 4, Members: []adscodec.DataType{
			{Name: "a", Type: "INT", DataType: 2, Size: 2}, {Name: "b", Type: "T_Gone", DataType: 65, Offset: 2, Size: 2}}},
	)
	add := func(name, typ string, id uint32, data []byte) {
		lists.Variables = append(lists.Variables, Variable{Symbol: adscodec.Symbol{Name: name, Type: typ, DataType: id, Size: uint32(len(data))}, Data: data})
	}
	axis := lists.Variables[0].Data
	add("M.list", "T_List", 65, bytes.Repeat([]byte{1, 0xFF}, 6))
	add("M.bytes", "T_Bytes", 65, []byte{1, 2, 0xAB})
	add("M.axes", "T_Axes", 65, append(bytes.Clone(axis), axis...))
	add("M.nothing", "T_Nothing", 65, make([]byte, 4))
	add("M.half", "T_Half", 65, []byte{1, 0, 2, 0})
	add("M.after", "INT", 2, []byte{5, 0})
	add("M.text", "STRING(3)", 30, []byte("a\"\\\x00"))
	add("M.date", "DT", 19, []byte{1, 0, 0, 0})
	add("M.long", "LDT", 21, bytes.Repeat([]byte{0xFF}, 8))

	for name, s := range map[string]*Snapshot{"example": example(t), "odd": odd, "no variables": none, "nothing": empty, "lists": lists} {
		var got bytes.Buffer
		if err := s.Write(&got); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if want := plainly(t, s); !bytes.Equal(got.Bytes(), want) {
			t.Errorf("%s:\n%s\nand encoding/json makes\n%s", name, &got, want)
		}
	}
}

// A number that JSON does not have is not written.
func TestWriteNoNumber(t *testing.T) {
	s := example(t)
	s.Types = table(t, append(axisTypes(), adscodec.DataType{Name: "E_Odd", Type: "LREAL", DataType: 5, Size: 8, Enum: []adscodec.EnumValue{{Name: "none", Value: math.NaN()}}})...)
	var b bytes.Buffer
	if err := s.Write(&b); !errors.Is(err, ErrFile) || b.Len() > 0 {
		t.Errorf("%v, %d bytes", err, b.Len())
	}
}

// JSON has no form for some dates. A value with one is not in the file, and its bytes are.
func TestValueWithoutAForm(t *testing.T) {
	o := &indenter{most: 100}
	w := valueWriter{to: o}
	w.BeginArray()
	w.Value(uint8(1))
	if w.Stopped() {
		t.Error("stopped at a number")
	}
	w.Value(time.Date(10_000, 1, 1, 0, 0, 0, 0, time.UTC))
	if !w.Stopped() || o.err != nil {
		t.Error("not stopped", o.err)
	}
}

// A snapshot that is large for Read is written, and ReadWithin reads it. One that is too
// large for any file is refused before a text is made of it, or as soon as the text is.
func TestWriteLarge(t *testing.T) {
	large := func(bytes uint32) *Snapshot {
		s := example(t)
		s.Types = table(t, append(axisTypes(), adscodec.DataType{Name: "T_Large", Type: "BYTE", DataType: 17, Size: bytes, Dimensions: []adscodec.Dimension{{Length: bytes}}})...)
		s.Variables = append(s.Variables, Variable{Symbol: adscodec.Symbol{Name: "M.large", Type: "T_Large", DataType: 65, Size: bytes}, Data: make([]byte, bytes)})
		return s
	}
	s := large(DefaultFile / 2)
	var b bytes.Buffer
	if err := s.Write(&b); err != nil || b.Len() <= DefaultFile {
		t.Fatalf("%d bytes, %v", b.Len(), err)
	}
	if _, err := Read(bytes.NewReader(b.Bytes())); !errors.Is(err, ErrLimit) {
		t.Error(err)
	}
	if got, err := readMost(bytes.NewReader(b.Bytes())); err != nil || len(got.Variables) != len(s.Variables) {
		t.Error(err)
	}
	// With the limit in the middle of each part of the file: a file has the bytes of all
	// values, or it is not written. Where only the values as text do not fit, it is.
	bare, err := most.encode(example(t), &texts{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	step := 1
	if measure.Race { // every place is tried without the race detector
		step = 7
	}
	for n := 0; n < 2*len(bare); n += step {
		in, out := most, new(bytes.Buffer)
		in.file = n
		err := in.write(example(t), out)
		if n <= len(bare) {
			if !errors.Is(err, ErrLimit) || out.Len() > 0 {
				t.Fatalf("a limit of %d for a file of %d: %d bytes, %v", n, len(bare)+1, out.Len(), err)
			}
			continue
		}
		if err != nil || out.Len() > n {
			t.Fatalf("a limit of %d for a file of %d: %d bytes, %v", n, len(bare)+1, out.Len(), err)
		}
		got, err := Read(out)
		if err != nil {
			t.Fatal(n, err)
		}
		sameBytes(t, example(t), got)
	}
	// More than 64 MiB of values are refused without a text of them.
	over := large(maxBytes)
	if n := allocated(func() { err = over.Write(io.Discard) }); !errors.Is(err, ErrLimit) || n > 64<<10 {
		t.Errorf("%d bytes allocated, %v", n, err)
	}
}

func sameBytes(t *testing.T, want, got *Snapshot) {
	t.Helper()
	if len(got.Variables) != len(want.Variables) {
		t.Fatalf("%d variables of %d", len(got.Variables), len(want.Variables))
	}
	for i, v := range got.Variables {
		if w := want.Variables[i]; v.Symbol.Name != w.Symbol.Name || v.Missing != w.Missing || !bytes.Equal(v.Data, w.Data) {
			t.Fatalf("%s: %q, %d bytes of %d", w.Symbol.Name, v.Missing, len(v.Data), len(w.Data))
		}
	}
}

// many is a snapshot with a number of variables of one type, which have bytes of 200.
func many(t *testing.T, variables int, typ adscodec.DataType, more ...adscodec.DataType) *Snapshot {
	t.Helper()
	s := example(t)
	s.Types = table(t, append(append(axisTypes(), more...), typ)...)
	data := bytes.Repeat([]byte{200}, int(typ.Size))
	for i := range variables {
		s.Variables = append(s.Variables, Variable{Symbol: adscodec.Symbol{Name: fmt.Sprintf("M.v%d", i), Type: typ.Name, DataType: typ.DataType, Size: typ.Size}, Data: data})
	}
	return s
}

func array8(name string, n uint32) adscodec.DataType {
	return adscodec.DataType{Name: name, Type: "USINT", DataType: 17, Size: n, Dimensions: []adscodec.Dimension{{Length: n}}}
}

// Large arrays have a text of many times their bytes. The file has their bytes, and the
// values of the others as text too: also where all the texts would not fit.
func TestWriteLongValues(t *testing.T) {
	t.Parallel()
	for name, s := range map[string]*Snapshot{
		"longer than one text": many(t, 2, array8("T_Large", 900_000)),
		"longer than all":      many(t, 60, array8("T_Middle", 100_000)),
	} {
		in, out := most, new(bytes.Buffer)
		in.file = MaxFile32
		if err := in.write(s, out); err != nil {
			t.Fatal(name, err)
		}
		if n := strings.Count(out.String(), `"value": `); n < len(example(t).Variables)-1 || n >= len(s.Variables) {
			t.Errorf("%s: %d values as text", name, n)
		}
		got, err := readMost(out)
		if err != nil {
			t.Fatal(name, err)
		}
		sameBytes(t, s, got)
	}
}

// The types say how much work the text of a value is, and a device says the types. The
// work for all of them has one bound, also for those whose text is left out.
func TestWriteWork(t *testing.T) {
	const size = 300
	union := func(name string, members int) adscodec.DataType {
		u := adscodec.DataType{Name: name, DataType: 65, Size: size}
		for i := range members {
			u.Members = append(u.Members, adscodec.DataType{Name: fmt.Sprintf("m%05d", i), Type: "T_Array", DataType: 65, Size: size})
		}
		return u
	}
	// One type that is too long is tried once.
	left := most.texts()
	if _, err := most.encode(many(t, 1000, union("U", 3400), array8("T_Array", size)), left, nil); err != nil {
		t.Fatal(err)
	}
	if used := maxTextParts - left.parts; used > 2_000_000 || !left.long["U"] {
		t.Errorf("%d parts", used)
	}
	// Many of them end when there is nothing left.
	s := example(t)
	var list []adscodec.DataType
	for i := range 60 {
		u := union(fmt.Sprintf("U%d", i), 100)
		list = append(list, u)
		s.Variables = append(s.Variables, Variable{Symbol: adscodec.Symbol{Name: "M." + u.Name, Type: u.Name, DataType: 65, Size: size}, Data: make([]byte, size)})
	}
	s.Types = table(t, append(append(axisTypes(), array8("T_Array", size)), list...)...)
	left = most.texts()
	left.parts = 100_000
	b, err := most.encode(s, left, nil)
	if err != nil || left.parts > 0 {
		t.Fatalf("%d parts left, %v", left.parts, err)
	}
	got, err := readMost(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	sameBytes(t, s, got)
}

// Writing takes no more than the bounds that reading has, for the file that is written,
// and the memory of one text that is left out. The figures are those of LIMITATIONS.md.
func TestWriteMemory(t *testing.T) {
	scale := 4 // the bounds are the same formulas
	if measure.Slow() {
		scale = 32
	}
	if os.Getenv("ADS_LARGE_FILES_REQUIRED") != "" {
		scale = 1
	}
	leaves := func(of leaf) func() string {
		return func() string { text, _, _ := leavesFile(of, 200_000/scale, 4); return text }
	}
	small := func(types, variables int) func() string {
		return func() string {
			var b strings.Builder
			b.WriteString(`{"complete":true,` + valuesHead + `,"types":[`)
			values := strings.Repeat(`,{"name":"eState","value":0}`, smallParts)[1:]
			for i := range types {
				fmt.Fprintf(&b, `%s{"name":"T_%05x","type":"DINT","size":4,"dataType":3,"enum":[%s]}`, strings.Repeat(",", min(i, 1)), i, values)
			}
			b.WriteString(`],"variables":[`)
			for i := range variables {
				fmt.Fprintf(&b, `%s{"name":"v%05x","type":"UDINT","indexGroup":0,"indexOffset":0,"size":4,"dataType":19,"flags":0,"hex":"00010000"}`, strings.Repeat(",", min(i, 1)), i)
			}
			b.WriteString(`]}`)
			content := b.String()
			return `{"format":"` + format + `","version":1,"sha256":"` + sum(compacted(content)) + `","content":` + content + `}`
		}
	}
	variables := MaxVariables / scale
	if most.file == MaxFile32 { // so many do not fit in the largest file there
		variables = min(variables, MaxVariables/2)
	}
	for name, file := range map[string]func() string{
		"types":      small(DefaultTypes/scale, 1),
		"variables":  small(1, variables),
		"numbers":    leaves(leaf{"UDINT", 4, 19, "00010000", "256"}),
		"wide texts": leaves(leaf{"WSTRING(2)", 6, 31, "610062000000", `"ab"`}),
		"dates":      leaves(leaf{"DT", 4, 19, "01000000", `"1970-01-01T00:00:01Z"`}),
		"structures in them": func() string {
			text, _, _ := valuesFile(7, 120_000/scale, 4, "USINT", wholeValue(120_000/scale))
			return text
		},
		"no value for them": func() string { text, _, _ := valuesFile(7, 120_000/scale, 8, "S0", nil); return text },
	} {
		s, err := readMost(strings.NewReader(file()))
		if err != nil {
			t.Fatal(name, err)
		}
		var out length
		took := measure.Of(func() any {
			err = s.Write(&out)
			return nil
		})
		types, small, texts := 0, 0, int(out)
		for _, typ := range s.Types.List() {
			types += 1 + len(typ.Members)
			small += len(typ.Enum) + len(typ.Dimensions) + len(typ.Attributes)
		}
		for _, v := range s.Variables {
			texts -= 2 * len(v.Data)
		}
		size := int(out)
		bound := readMemory + readFactor*size + typeMemory*types + variableMemory*len(s.Variables) + partMemory*small + valueMemory*texts + 4*maxText
		atOnce := peakMemory + peakFactor*size + peakType*types + peakVariable*len(s.Variables) + peakPart*small
		t.Logf("%s: a file of %d bytes: %d bytes allocated of %d (%.0f %%, %.1f times the file), %d in use at one time of %d (%.0f %%, %.1f times the file, %d looks), in %v", name, size,
			took.Allocated, bound, 100*float64(took.Allocated)/float64(bound), float64(took.Allocated)/float64(size),
			took.Peak, atOnce, 100*float64(took.Peak)/float64(atOnce), float64(took.Peak)/float64(size), took.Samples, took.Time)
		if err != nil || took.Allocated > bound || took.Peak > atOnce {
			t.Errorf("%s: over a bound: %+v, %v", name, took, err)
		}
	}
}

type length int

func (c *length) Write(p []byte) (int, error) { *c += length(len(p)); return len(p), nil }

// Two names that are the same in a file, as no UTF-8 is in JSON, are no text that reading
// takes. The bytes are written all the same.
func TestWriteTextThatIsNotRead(t *testing.T) {
	s := example(t)
	s.Types = table(t, append(axisTypes(), adscodec.DataType{Name: "ST_Odd", DataType: 65, Size: 2, Members: []adscodec.DataType{
		{Name: "a\xfe", Type: "USINT", DataType: 17, Size: 1}, {Name: "a\xff", Type: "USINT", DataType: 17, Size: 1, Offset: 1}}})...)
	s.Variables = append(s.Variables, Variable{Symbol: adscodec.Symbol{Name: "M.odd", Type: "ST_Odd", DataType: 65, Size: 2}, Data: []byte{1, 2}})
	var b bytes.Buffer
	if err := s.Write(&b); err != nil {
		t.Fatal(err)
	}
	got, err := Read(&b)
	if err != nil {
		t.Fatal(err)
	}
	sameBytes(t, s, got)
}
