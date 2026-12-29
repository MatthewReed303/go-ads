// SPDX-License-Identifier: MIT

package adscodec

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/internal/measure"
)

// What a type table takes when it is decoded and prepared, as three measurements with a
// bound each: all that is allocated, what is in use at one time, and the work, which
// NewTypes counts in the same estimate that TypeLimits.Memory bounds, so that a table
// within the limit is also one within the work. The tables have what takes the most for
// their bytes: entries with nothing, names of enumerations without letters, members,
// types that extend one, and long texts.
// What decoding a type table of n bytes takes: tableBase + tableFactor*n allocated in
// all, and tableBase + tablePeak*n in use at one time, which is what it keeps. That is
// more than the estimate that is counted while it decodes, parseMemoryBase +
// parseMemoryFactor*n: the estimate is without what the allocator rounds up, as the
// documentation of DataType.Memory says.
const (
	tableBase   = 1 << 20
	tableFactor = 32
	tablePeak   = 16
	// What NewTypes allocates in all for entries of m bytes by its estimate:
	// typesMemoryBase + preparedFactor*m. What it has in use is under its limit.
	preparedFactor = 8
)

func TestTypeTableTakesWhatItsBytesSay(t *testing.T) {
	entries := func(n int, each func(i int) DataType) (list []DataType) {
		for i := range n {
			list = append(list, each(i))
		}
		return list
	}
	text := strings.Repeat("c", 200)
	for name, list := range map[string][]DataType{
		"entries with a name": entries(60000, func(i int) DataType {
			return DataType{Name: fmt.Sprintf("T%d", i), Type: "BYTE", Size: 1, DataType: 17}
		}),
		"names of an enumeration": entries(200, func(i int) DataType {
			e := DataType{Name: fmt.Sprintf("E%d", i), Type: "INT", Size: 2, DataType: 2, Flags: TypeFlagEnum}
			for j := range 500 {
				e.Enum = append(e.Enum, EnumValue{Name: fmt.Sprintf("eState_%d", j), Value: int64(j)})
			}
			return e
		}),
		"members": entries(1000, func(i int) DataType {
			s := DataType{Name: fmt.Sprintf("S%d", i), Size: 100, DataType: 65}
			for j := range 100 {
				s.Members = append(s.Members, DataType{Name: fmt.Sprintf("m%d", j), Type: "BYTE", Size: 1, DataType: 17, Offset: uint32(j)})
			}
			return s
		}),
		"types that extend one": heirsOf(500, 20),
		"long texts": entries(8000, func(i int) DataType {
			return DataType{Name: fmt.Sprintf("T%d_%s", i, text), Type: "BYTE", Size: 1, DataType: 17, Comment: text, Attributes: []Attribute{{Name: text, Value: text}}}
		}),
	} {
		var b []byte
		var err error
		own := 0
		for _, e := range list {
			if b, err = e.Append(b); err != nil {
				t.Fatal(name, err)
			}
			own += e.memory()
		}
		var parsed []DataType
		count := uint32(len(list))
		read := measure.Of(func() any { parsed, err = ParseDataTypes(b, count); return parsed })
		runtime.KeepAlive(b) // until here: Kept is beside the bytes of the table
		if err != nil {
			t.Fatal(name, err)
		}
		most, atOnce := tableBase+tableFactor*len(b), tableBase+tablePeak*len(b)
		t.Logf("%s: decoding %d entries of %d bytes: %d allocated, %d in use at one time (%d looks), %d kept, of %d, in %v",
			name, count, len(b), read.Allocated, read.Peak, read.Samples, read.Kept, most, read.Time)
		if read.Allocated > most || read.Peak > atOnce || read.Kept > atOnce {
			t.Errorf("%s: decoding takes %+v, and the bounds are %d in all and %d at one time", name, read, most, atOnce)
		}
		var types *Types
		made := measure.Of(func() any { types, err = NewTypes(parsed, TypeLimits{}); return types })
		if err != nil {
			t.Fatal(name, err)
		}
		limit := typesMemoryBase + typesMemoryFactor*own
		t.Logf("%s: preparing them, %d bytes by the estimate: %d allocated, %d in use at one time (%d looks), %d kept, of %d, in %v",
			name, own, made.Allocated, made.Peak, made.Samples, made.Kept, limit, made.Time)
		if all := typesMemoryBase + preparedFactor*own; made.Allocated > all || made.Peak > limit || made.Kept > limit {
			t.Errorf("%s: preparing takes %+v, and the limit is %d, and %d in all", name, made, limit, all)
		}
	}
}

// The figures of LIMITATIONS.md for a type table of 16 MiB, which is what a frame of a
// client has by default, are those of the bounds here.
func TestWorstCaseOfATableIsWhatTheDocumentSays(t *testing.T) {
	const table int64 = 16 << 20
	measure.Figures(t, "../LIMITATIONS.md", map[string]string{
		"allocated in all":   measure.MiB(tableBase + tableFactor*table),
		"in use at one time": measure.MiB(tableBase + tablePeak*table),
	})
}
