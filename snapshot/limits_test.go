// SPDX-License-Identifier: MIT

package snapshot

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/internal/measure"
)

// boundary is one thing that a limit counts: with gives what the package says to an
// input that has n of it. An input with as many as the limit is taken, and one with one
// more is refused with ErrLimit.
type boundary struct {
	of    string
	limit int
	with  func(t *testing.T, n int) error
	bits  int  // it is a limit only where an address has so many bits; 0: everywhere
	slow  bool // it takes many seconds with the race detector or with coverage: not run with them, unless the large files are asked for
	large bool // it needs the memory of a file of MaxFile bytes: see ADS_LARGE_FILES_REQUIRED
	// refused is what one more than the limit is refused with, when that is not
	// ErrLimit: a variable with a name that is too long has no name that a variable can
	// have, and is ErrFile.
	refused error
}

// Every limit of the package, by its name in the source, with the inputs that have
// exactly as many as it allows and one more: where a file is read, where a snapshot in
// memory is checked before it is written, compared or restored, and where one is taken
// from a device. A limit that is added to the package and not here fails the test.
func TestEveryLimitAtItAndOneOver(t *testing.T) {
	t.Parallel()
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
	file := func(complete bool, types, variables string) string {
		content := fmt.Sprintf(`{"complete":%t,%s,"types":[%s],"variables":[%s]}`, complete, valuesHead, types, variables)
		return `{"format":"` + format + `","version":1,"sha256":"` + sum(compacted(content)) + `","content":` + content + `}`
	}
	// asked reads the file of a snapshot of nothing with limits.
	asked := func(l Limits) error {
		_, err := ReadWithin(strings.NewReader(file(true, "", "")), l)
		return err
	}
	read := func(text string) error {
		_, err := readMost(strings.NewReader(text))
		return err
	}
	const (
		missing = `{"name":"%x","type":"X","indexGroup":0,"indexOffset":0,"size":1,"dataType":17,"flags":0,"missing":"x"}`
		typ     = `{"name":"%x","size":1,"dataType":65}`
	)
	// A snapshot in memory with variables of bytes each: what Write, Compare, Validate
	// and Restore check before anything else.
	inMemory := func(t *testing.T, variables, bytes int, types ...adscodec.DataType) error {
		s := &Snapshot{Types: table(t, types...)}
		data := make([]byte, bytes)
		for i := range variables {
			s.Variables = append(s.Variables, Variable{Symbol: adscodec.Symbol{Name: fmt.Sprintf("v%d", i), Size: uint32(bytes)}, Data: data})
		}
		return most.check(s)
	}
	// What is taken of one variable M.x of an array of n elements, by a picker that has
	// looked at so many parts and has so many bytes of values already.
	picked := func(t *testing.T, element adscodec.DataType, n, looked int, bytes uint64, o Options) (int, error) {
		array := adscodec.DataType{Name: "T_Many", Type: element.Name, DataType: 65, Size: element.Size * uint32(n), Dimensions: []adscodec.Dimension{{Length: uint32(n)}}}
		types, err := adscodec.NewTypes([]adscodec.DataType{element, array}, adscodec.TypeLimits{})
		if err != nil {
			t.Fatal(err)
		}
		p := newPicker(t.Context(), types)
		p.looked, p.bytes = looked, bytes
		_, _, err = p.pick([]adscodec.Symbol{{Name: "M.x", Type: "T_Many", Size: array.Size, DataType: 65, Group: adscodec.GroupMemory}}, o)
		return p.looked - looked, err
	}
	kept := adscodec.DataType{Name: "T_Kept", DataType: 65, Size: 1, Members: []adscodec.DataType{{Name: "a", Type: "BYTE", DataType: 65, Size: 1, Flags: typePersistent}}}
	octet := adscodec.DataType{Name: "T_Byte", Type: "BYTE", DataType: 17, Size: 1}

	limits := map[string][]boundary{
		"MaxFile": {
			{of: "bytes of a file", limit: MaxFile, large: true, bits: 64, with: func(t *testing.T, n int) error {
				// The file of a snapshot of nothing, with white space after it.
				text := file(true, "", "")
				_, err := readMost(&pieces{list: []piece{{text, 1}, {" ", n - len(text)}}, left: n})
				return err
			}},
			{of: "bytes that a reader says that it has", limit: MaxFile, bits: 64, with: func(t *testing.T, n int) error {
				if n > MaxFile {
					_, err := readMost(sized{n}) // and nothing of it is read
					return err
				}
				return nil // the case above
			}},
			{of: "bytes that limits ask for", limit: MaxFile, bits: 64, with: func(t *testing.T, n int) error { return asked(Limits{File: n}) }},
		},
		"MaxFile32": {
			// The limits of a platform with addresses of 32 bits, read on every platform.
			{of: "bytes of a file where an address has 32 bits", limit: MaxFile32, slow: true, with: func(t *testing.T, n int) error {
				if maxFile(32) != MaxFile32 || maxFile(64) != MaxFile {
					t.Error(maxFile(32), maxFile(64))
				}
				text := file(true, "", "")
				_, err := limits{maxFile(32), MaxVariables, MaxTypes, maxBytes}.read(&pieces{list: []piece{{text, 1}, {" ", n - len(text)}}, left: n})
				return err
			}},
			{of: "bytes that limits ask for", limit: MaxFile32, bits: 32, with: func(t *testing.T, n int) error { return asked(Limits{File: n}) }},
		},
		"DefaultFile": {
			{of: "bytes of a file that is read with no limits", limit: DefaultFile, with: func(t *testing.T, n int) error {
				text := file(true, "", "")
				_, err := Read(&pieces{list: []piece{{text, 1}, {" ", n - len(text)}}, left: n})
				return err
			}},
			{of: "bytes of a file that is read with as many asked for", limit: DefaultFile + 4096, with: func(t *testing.T, n int) error {
				text := file(true, "", "")
				_, err := ReadWithin(&pieces{list: []piece{{text, 1}, {" ", n - len(text)}}, left: n}, Limits{File: DefaultFile + 4096})
				return err
			}},
		},
		"DefaultVariables": {
			{of: "variables of a file that is read with no limits", limit: DefaultVariables, with: func(t *testing.T, n int) error {
				_, err := Read(strings.NewReader(file(false, "", list(n, `{"name":"%x","missing":"x"}`))))
				return err
			}},
			{of: "variables of a file that is read with as many asked for", limit: DefaultVariables + 7, with: func(t *testing.T, n int) error {
				_, err := ReadWithin(strings.NewReader(file(false, "", list(n, `{"name":"%x","missing":"x"}`))), Limits{Variables: DefaultVariables + 7})
				return err
			}},
		},
		"DefaultTypes": {
			{of: "types of a file that is read with no limits", limit: DefaultTypes, with: func(t *testing.T, n int) error {
				_, err := Read(strings.NewReader(file(true, list(n, typ), "")))
				return err
			}},
			{of: "types of a file that is read with as many asked for", limit: DefaultTypes + 7, with: func(t *testing.T, n int) error {
				_, err := ReadWithin(strings.NewReader(file(true, list(n, typ), "")), Limits{Types: DefaultTypes + 7})
				return err
			}},
			{of: "attributes of a type of a file that is read with no limits", limit: smallParts*(DefaultTypes+1) - 1, with: func(t *testing.T, n int) error {
				_, err := Read(strings.NewReader(file(true, `{"name":"T","size":1,"dataType":65,"attributes":[`+list(n, `{}`)+`]}`, "")))
				return err
			}},
		},
		"MaxVariables": {
			{of: "variables of a file", limit: MaxVariables, slow: true, with: func(t *testing.T, n int) error {
				return read(file(false, "", list(n, `{"name":"%x","missing":"x"}`))) // as short as a variable can be written
			}},
			{of: "variables that limits ask for", limit: MaxVariables, with: func(t *testing.T, n int) error { return asked(Limits{Variables: n}) }},
			{of: "variables of a snapshot in memory", limit: MaxVariables, with: func(t *testing.T, n int) error { return inMemory(t, n, 1) }},
			{of: "variables that are taken", limit: MaxVariables, slow: true, with: func(t *testing.T, n int) error {
				_, err := picked(t, octet, n, 0, 0, Options{Patterns: []string{"M.x[*]"}})
				return err
			}},
		},
		"MaxTypes": {
			{of: "types of a file", limit: MaxTypes, slow: true, with: func(t *testing.T, n int) error { return read(file(true, list(n, typ), "")) }},
			{of: "types that limits ask for", limit: MaxTypes, with: func(t *testing.T, n int) error { return asked(Limits{Types: n}) }},
			{of: "a type of a file and its members", limit: MaxTypes, slow: true, with: func(t *testing.T, n int) error {
				return read(file(true, `{"name":"T","size":1,"dataType":65,"members":[`+list(n-1, `{"name":"m%x","type":"USINT","size":1,"dataType":17}`)+`]}`, ""))
			}},
			{of: "values of an enumeration of a file", limit: MaxTypes, slow: true, with: func(t *testing.T, n int) error {
				return read(file(true, `{"name":"T","type":"DINT","size":4,"dataType":3,"enum":[`+list(n, `{"value":0}`)+`]}`, ""))
			}},
			{of: "types and members of a snapshot in memory", limit: MaxTypes, with: func(t *testing.T, n int) error {
				one := adscodec.DataType{Name: "T", DataType: 65, Size: 1, Members: make([]adscodec.DataType, n-1)}
				for i := range one.Members {
					one.Members[i] = adscodec.DataType{Name: fmt.Sprintf("m%d", i), Type: "USINT", DataType: 17, Size: 1}
				}
				return inMemory(t, 0, 0, one)
			}},
		},
		"smallParts": {
			{of: "attributes of a type of a file", limit: smallParts*(MaxTypes+1) - 1, slow: true, with: func(t *testing.T, n int) error {
				return read(file(true, `{"name":"T","type":"DINT","size":4,"dataType":3,"attributes":[`+list(n, `{}`)+`]}`, ""))
			}},
			{of: "attributes of a variable of a file", limit: smallParts*(MaxTypes+1) - 1, slow: true, with: func(t *testing.T, n int) error {
				return read(file(false, "", strings.Replace(missing, `"missing"`, `"attributes":[`+list(n, `{}`)+`],"missing"`, 1)))
			}},
		},
		"maxName": {
			{of: "bytes of the name of a variable of a file", limit: maxName, refused: ErrFile, with: func(t *testing.T, n int) error {
				return read(file(false, "", strings.Replace(missing, "%x", strings.Repeat("n", n), 1)))
			}},
			{of: "bytes of the name of a type of a file", limit: maxName, with: func(t *testing.T, n int) error {
				return read(file(true, strings.Replace(typ, "%x", strings.Repeat("n", n), 1), ""))
			}},
			{of: "bytes of the name of a member of a file", limit: maxName, with: func(t *testing.T, n int) error {
				return read(file(true, `{"name":"T","size":1,"dataType":65,"members":[{"name":"`+strings.Repeat("n", n)+`","type":"USINT","size":1,"dataType":17}]}`, ""))
			}},
			{of: "bytes of the name of a variable in memory", limit: maxName, refused: ErrFile, with: func(t *testing.T, n int) error {
				s := &Snapshot{Types: table(t), Variables: []Variable{{Symbol: adscodec.Symbol{Name: strings.Repeat("n", n), Size: 1}, Data: []byte{0}}}}
				return most.check(s)
			}},
			{of: "bytes of the type of a variable of a file", limit: maxName, refused: ErrFile, with: func(t *testing.T, n int) error {
				return read(file(false, "", strings.Replace(missing, `"X"`, `"`+strings.Repeat("n", n)+`"`, 1)))
			}},
			{of: "bytes of the type that a type of a file stands for", limit: maxName, with: func(t *testing.T, n int) error {
				return read(file(true, `{"name":"T","type":"`+strings.Repeat("n", n)+`","size":1,"dataType":17}`, ""))
			}},
		},
		// One more than these two is no error: the file has the bytes of the value and no text.
		"maxText": {
			{of: "bytes of the text of a value", limit: maxText, with: func(t *testing.T, n int) error {
				return textOf(t, append(bytes.Repeat([]byte("a"), n-2), 0), fmt.Sprintf("STRING(%d)", n-2), most.texts())
			}},
		},
		"maxTextParts": {
			{of: "parts of the values that are written as text", limit: maxTextParts, with: func(t *testing.T, n int) error {
				one := most.texts()
				if err := textOf(t, []byte{1, 0}, "INT", one); err != nil {
					return err
				}
				left := most.texts()
				left.parts -= n - (maxTextParts - one.parts) // what values before this one took
				return textOf(t, []byte{1, 0}, "INT", left)
			}},
		},
		"maxDepth": {
			{of: "members inside each other in a file", limit: maxDepth, with: func(t *testing.T, n int) error {
				return read(file(true, `{"name":"T","size":1,"dataType":65`+strings.Repeat(`,"members":[{"name":"m","size":1,"dataType":65`, n)+strings.Repeat(`}]`, n)+`}`, ""))
			}},
		},
		"maxBytes": {
			// A file has fewer bytes than that where an address has 32 bits.
			{of: "bytes of the values of a file", bits: 64, limit: maxBytes, large: true, with: func(t *testing.T, n int) error {
				const each = 1 << 20
				array := fmt.Sprintf(`{"name":"A","type":"USINT","size":%d,"dataType":17,"dimensions":[{"Lower":0,"Length":%d}]}`, each, each)
				content := []piece{{fmt.Sprintf(`{"complete":true,%s,"types":[%s],"variables":[`, valuesHead, array), 1}}
				for i := range n / each {
					content = append(content, piece{fmt.Sprintf(`%s{"name":"v%d","type":"A","indexGroup":0,"indexOffset":0,"size":%d,"dataType":17,"flags":0,"hex":"`, strings.Repeat(",", min(i, 1)), i, each), 1},
						piece{"00", each}, piece{`"}`, 1})
				}
				for i := range n % each {
					content = append(content, piece{fmt.Sprintf(`,{"name":"w%d","type":"USINT","indexGroup":0,"indexOffset":0,"size":1,"dataType":17,"flags":0,"hex":"00"}`, i), 1})
				}
				_, err := readMost(wrapped(append(content, piece{`]}`, 1})))
				return err
			}},
			{of: "bytes of the values of a snapshot in memory", limit: maxBytes, with: func(t *testing.T, n int) error {
				const each = 1 << 20
				s := &Snapshot{Types: table(t)}
				data := make([]byte, each)
				for i := range n / each {
					s.Variables = append(s.Variables, Variable{Symbol: adscodec.Symbol{Name: fmt.Sprintf("v%d", i), Size: each}, Data: data})
				}
				for i := range n % each {
					s.Variables = append(s.Variables, Variable{Symbol: adscodec.Symbol{Name: fmt.Sprintf("w%d", i), Size: 1}, Data: data[:1]})
				}
				return most.check(s)
			}},
			{of: "bytes of the values that are taken", limit: maxBytes, with: func(t *testing.T, n int) error {
				_, err := picked(t, octet, 9, 0, uint64(n-9), Options{Patterns: []string{"M.x"}})
				return err
			}},
		},
		"maxLooked": {
			{of: "parts that are looked at for what is kept", limit: maxLooked, with: func(t *testing.T, n int) error {
				// A picker that has looked at all but as many as this variable takes.
				looks, err := picked(t, kept, 9, 0, 0, Options{})
				if err != nil || looks < 9 {
					t.Fatal(looks, err)
				}
				_, err = picked(t, kept, 9, n-looks, 0, Options{})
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
			if b.bits != 0 && b.bits != strconv.IntSize {
				t.Logf("%s, %s: a limit where an address has %d bits", name, b.of, b.bits)
				continue
			}
			if b.large && os.Getenv("ADS_LARGE_FILES_REQUIRED") == "" {
				t.Logf("%s, %s: not run: set ADS_LARGE_FILES_REQUIRED=1 on a machine with 1 GiB of memory to spare", name, b.of)
				continue
			}
			if b.slow && measure.Slow() && os.Getenv("ADS_LARGE_FILES_REQUIRED") == "" {
				t.Logf("%s, %s: not run with the race detector or with coverage: set ADS_LARGE_FILES_REQUIRED=1", name, b.of)
				continue
			}
			start := time.Now()
			if err := b.with(t, b.limit); err != nil {
				t.Errorf("%s: %d %s: %v", name, b.limit, b.of, err)
			}
			if err := b.with(t, b.limit+1); !errors.Is(err, cmp.Or(b.refused, ErrLimit)) {
				t.Errorf("%s: %d %s, one more than the limit: %v", name, b.limit+1, b.of, err)
			}
			t.Logf("%s, %s: with %d and with one more, in %v", name, b.of, b.limit, time.Since(start).Round(time.Millisecond))
		}
	}
}

// textOf says whether a file has the value of a variable as text, with ErrLimit when not.
func textOf(t *testing.T, data []byte, typ string, left *texts) error {
	t.Helper()
	s := &Snapshot{Types: table(t), Variables: []Variable{{Symbol: adscodec.Symbol{Name: "v", Type: typ, DataType: 65, Size: uint32(len(data))}, Data: data}}}
	b, err := most.encode(s, left, nil)
	if err != nil || !bytes.Contains(b, []byte(`"hex": "`+hex.EncodeToString(data)+`"`)) {
		t.Fatal("no bytes in the file", err)
	}
	if !bytes.Contains(b, []byte(`"value": `)) {
		return ErrLimit
	}
	return nil
}

// The members that types inherit count for the limit of types, whether a file lists them or
// not, and a file with too many of them is refused before they are made.
func TestInheritedMembersCount(t *testing.T) {
	const members, heirs = 1000, 900 // as few as 2801 types and members in the file
	var types strings.Builder
	types.WriteString(`{"name":"Base","size":1000,"dataType":65,"members":[`)
	for i := range members {
		if i > 0 {
			types.WriteString(",")
		}
		fmt.Fprintf(&types, `{"name":"m%d","type":"BYTE","dataType":17,"size":1,"offset":%d}`, i, i)
	}
	types.WriteString("]}")
	file := func(heirs int) string {
		text := types.String()
		for i := range heirs {
			text += fmt.Sprintf(`,{"name":"H%d","type":"Base","size":1001,"dataType":65,"members":[{"name":"own","type":"BYTE","dataType":17,"size":1,"offset":1000}]}`, i)
		}
		content := fmt.Sprintf(`{"complete":true,%s,"types":[%s],"variables":[]}`, valuesHead, text)
		return `{"format":"` + format + `","version":1,"sha256":"` + sum(compacted(content)) + `","content":` + content + `}`
	}
	few := file(2)
	const total = 3 + members + 2*(members+1)
	s, err := ReadWithin(strings.NewReader(few), Limits{Types: total})
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := s.Types.Lookup("H1"); len(e.Members) != members+1 {
		t.Errorf("%d members", len(e.Members))
	}
	if _, err := ReadWithin(bytes.NewReader(written(t, s)), Limits{Types: total}); err != nil {
		t.Errorf("with all of them listed: %v", err)
	}
	if _, err := ReadWithin(strings.NewReader(few), Limits{Types: total - 1}); !errors.Is(err, ErrLimit) || !errors.Is(err, ErrFile) {
		t.Error("one more:", err)
	}
	many := file(heirs)
	took := measure.Of(func() any { _, err = Read(strings.NewReader(many)); return nil })
	if !errors.Is(err, ErrLimit) {
		t.Error(err)
	}
	if took.Peak > 4<<20 { // the limit of the memory alone lets more of the 900,000 be made: 4.8 MB
		t.Errorf("%d bytes in use at one time", took.Peak)
	}
}
