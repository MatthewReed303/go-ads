// SPDX-License-Identifier: MIT

package snapshot

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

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
	read := func(text string) error {
		_, err := Read(strings.NewReader(text))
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
			{of: "bytes of a file", limit: MaxFile, large: true, with: func(t *testing.T, n int) error {
				// The file of a snapshot of nothing, with white space after it.
				text := file(true, "", "")
				_, err := Read(&pieces{list: []piece{{text, 1}, {" ", n - len(text)}}, left: n})
				return err
			}},
			{of: "bytes that a reader says that it has", limit: MaxFile, with: func(t *testing.T, n int) error {
				if n > MaxFile {
					_, err := Read(sized{n}) // and nothing of it is read
					return err
				}
				return nil // the case above
			}},
		},
		"MaxVariables": {
			{of: "variables of a file", limit: MaxVariables, with: func(t *testing.T, n int) error {
				return read(file(false, "", list(n, `{"name":"%x","missing":"x"}`))) // as short as a variable can be written
			}},
			{of: "variables of a snapshot in memory", limit: MaxVariables, with: func(t *testing.T, n int) error { return inMemory(t, n, 1) }},
			{of: "variables that are taken", limit: MaxVariables, with: func(t *testing.T, n int) error {
				_, err := picked(t, octet, n, 0, 0, Options{Patterns: []string{"M.x[*]"}})
				return err
			}},
		},
		"MaxTypes": {
			{of: "types of a file", limit: MaxTypes, with: func(t *testing.T, n int) error { return read(file(true, list(n, typ), "")) }},
			{of: "a type of a file and its members", limit: MaxTypes, with: func(t *testing.T, n int) error {
				return read(file(true, `{"name":"T","size":1,"dataType":65,"members":[`+list(n-1, `{"name":"m%x","type":"USINT","size":1,"dataType":17}`)+`]}`, ""))
			}},
			{of: "values of an enumeration of a file", limit: MaxTypes, with: func(t *testing.T, n int) error {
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
			{of: "attributes of a type of a file", limit: smallParts*(MaxTypes+1) - 1, with: func(t *testing.T, n int) error {
				return read(file(true, `{"name":"T","type":"DINT","size":4,"dataType":3,"attributes":[`+list(n, `{}`)+`]}`, ""))
			}},
			{of: "attributes of a variable of a file", limit: smallParts*(MaxTypes+1) - 1, with: func(t *testing.T, n int) error {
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
		},
		"maxDepth": {
			{of: "members inside each other in a file", limit: maxDepth, with: func(t *testing.T, n int) error {
				return read(file(true, `{"name":"T","size":1,"dataType":65`+strings.Repeat(`,"members":[{"name":"m","size":1,"dataType":65`, n)+strings.Repeat(`}]`, n)+`}`, ""))
			}},
		},
		"maxBytes": {
			{of: "bytes of the values of a file", limit: maxBytes, large: true, with: func(t *testing.T, n int) error {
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
				_, err := Read(wrapped(append(content, piece{`]}`, 1})))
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
			if b.large && os.Getenv("ADS_LARGE_FILES_REQUIRED") == "" {
				t.Logf("%s, %s: not run: set ADS_LARGE_FILES_REQUIRED=1 on a machine with 1 GiB of memory to spare", name, b.of)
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
