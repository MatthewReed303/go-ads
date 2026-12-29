// SPDX-License-Identifier: MIT

package client

import (
	"cmp"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/measure"
)

func typeEntry(name, typ string, id, size uint32, members ...adscodec.DataType) adscodec.DataType {
	return adscodec.DataType{Name: name, Type: typ, DataType: id, Size: size, Members: members}
}

// typed is a device that has types and nothing else.
type typed struct {
	types    []adscodec.DataType
	version  func(n int) byte    // of the nth question, from 0; nil: always 1
	flags    uint32              // of the upload information
	noSingle adscodec.ReturnCode // the answer to a question for one type, if not 0
	page     adscodec.CodePage   // of the upload information
	noTable  bool
	raw      []byte // in place of the entry of a type
}

// serve answers until the connection ends.
func (p typed) serve(d *device) {
	versions := 0
	for {
		h, err := d.Next()
		if err != nil {
			return
		}
		b, _ := d.Body()
		reply := number(uint32(adscodec.CodeSymbolNotFound))
		if r, err := adscodec.ParseReadRequest(b); h.Command == adscodec.CmdRead && err == nil {
			switch r.Group {
			case adscodec.GroupSymbolVersion:
				v := byte(1)
				if p.version != nil {
					v = p.version(versions)
				}
				versions++
				if reply = counted(v); v == 0 {
					reply = codeOnly(adscodec.CodeBusy)
				}
			case adscodec.GroupUploadInfo2, adscodec.GroupTypeUpload:
				var table []byte
				for _, e := range p.types {
					table, _ = e.Append(table)
				}
				if reply = counted(table...); r.Group == adscodec.GroupUploadInfo2 {
					info := adscodec.UploadInfo{Types: uint32(len(p.types)), TypeBytes: uint32(len(table)), Flags: p.flags, CodePage: p.page}
					reply = counted(info.Append(nil)...)
				}
				if p.noTable {
					reply = codeOnly(adscodec.CodeServiceNotSupported)
				}
			}
		}
		if r, err := adscodec.ParseReadWriteRequest(b); h.Command == adscodec.CmdReadWrite && err == nil && r.Group == adscodec.GroupTypeByName {
			reply = codeOnly(adscodec.CodeSymbolNotFound)
			for _, e := range p.types {
				if e.Name+"\x00" == string(r.Data) {
					one, _ := e.Append(nil)
					reply = counted(one...)
				}
			}
			if p.noSingle != 0 {
				reply = codeOnly(p.noSingle)
			}
			if p.raw != nil {
				reply = counted(p.raw...)
			}
		}
		d.send(answerTo(h), reply)
	}
}

// defined asks a program for the definition of a symbol of type ST_X.
func defined(t *testing.T, p typed, s adscodec.Symbol, opts ...Option) (def definition, err error) {
	t.Helper()
	run(t, opts, func(t *testing.T, c *Client, d *device) {
		done := make(chan struct{})
		go func() { defer close(done); p.serve(d) }()
		def, err = c.Device(plcAddr).define(t.Context(), s)
		_ = c.Close()
		<-done
	})
	return def, err
}

const bigType = 65 // the data type ID of a structure (ADST_BIGTYPE)

var structured = adscodec.Symbol{Name: "Main.x", Type: "ST_X", DataType: bigType, Size: 4}

func outer(members ...adscodec.DataType) []adscodec.DataType {
	return []adscodec.DataType{typeEntry("ST_X", "", bigType, 4, members...)}
}

// Everything that changes what the bytes mean ends a subscription, also deep in the
// type, and also when the device does not tell enough.
func TestDefinition(t *testing.T) {
	number := typeEntry("a", "T_Number", 3, 4)
	base := typed{types: append(outer(number), typeEntry("T_Number", "DINT", 3, 4))}
	enum := func(values ...adscodec.EnumValue) typed {
		e := typeEntry("T_Number", "DINT", 3, 4)
		e.Enum = values
		return typed{types: append(outer(number), e)}
	}
	baseless := typeEntry("T_Number", "", 3, 4)
	baseless.Enum = []adscodec.EnumValue{{Name: "on", Value: int64(1)}}
	text := typed{types: outer(typeEntry("a", "STRING(3)", 30, 4))}
	foreign := enum(adscodec.EnumValue{Name: "\u00e9", Value: int64(1)})
	foreign.page = 1250
	named := typed{types: append(outer(number), baseless)}
	list := func(length uint32) typed {
		a := typeEntry("ARRAY", "INT", 2, 4)
		a.Dimensions = []adscodec.Dimension{{Length: length}}
		return typed{types: append(outer(typeEntry("a", "ARRAY", bigType, 4)), a)}
	}
	// int16s has a member INT16, or an array of it, and no entry for the type.
	int16s := func(size uint32, lengths ...uint32) typed {
		a := typeEntry("a", "INT16", 2, size)
		for _, n := range lengths {
			a.Dimensions = append(a.Dimensions, adscodec.Dimension{Length: n})
		}
		return typed{types: outer(a)}
	}
	commented := typeEntry("T_Number", "DINT", 3, 4)
	commented.Comment = "only words"
	for name, c := range map[string]struct {
		was, now typed
		same     bool
	}{
		"the same":                                 {base, base, true},
		"another encoding of every STRING":         {text, typed{types: text.types, flags: adscodec.UploadFlagUTF8Strings}, false},
		"the same, without a STRING":               {base, typed{types: base.types, flags: adscodec.UploadFlagUTF8Strings}, true},
		"a name that cannot be read":               {foreign, foreign, false},
		"another comment":                          {base, typed{types: append(outer(number), commented)}, true},
		"read as a whole table":                    {base, typed{types: base.types, noSingle: adscodec.CodeServiceNotSupported}, true},
		"another table":                            {base, typed{types: append(outer(number), typeEntry("T_Number", "REAL", 4, 4)), noSingle: adscodec.CodeInvalidIndexGroup}, false},
		"what an alias stands for":                 {base, typed{types: append(outer(number), typeEntry("T_Number", "UDINT", 19, 4))}, false},
		"the names of an enumeration":              {enum(adscodec.EnumValue{Name: "on", Value: int64(1)}), enum(adscodec.EnumValue{Name: "off", Value: int64(1)}), false},
		"the bounds of an array":                   {list(2), list(1), false},
		"a number or enumeration without an entry": {typed{types: outer(number)}, typed{types: outer(number)}, false},
		"an entry with an ID only":                 {typed{types: append(outer(number), typeEntry("T_Number", "", 3, 4))}, typed{types: append(outer(number), typeEntry("T_Number", "", 3, 4))}, false},
		"an entry of itself":                       {typed{types: append(outer(number), typeEntry("T_Number", "T_Number", 3, 4))}, typed{types: append(outer(number), typeEntry("T_Number", "T_Number", 3, 4))}, false},
		"an enumeration without a base type":       {named, named, true},
		"it has an entry now":                      {typed{types: outer(number)}, base, false},
		"a structure without an entry":             {typed{types: outer(typeEntry("a", "ST_Y", bigType, 4))}, typed{types: outer(typeEntry("a", "ST_Y", bigType, 4))}, false},
		"the same, from a whole table":             {typed{types: outer(typeEntry("a", "ST_Y", bigType, 4)), noSingle: adscodec.CodeServiceNotSupported}, base, false},
		"a structure without members":              {typed{types: outer()}, typed{types: outer()}, false},
		"INT as TwinCAT 2 names it":                {int16s(2), int16s(2), true},
		"the same, from a whole table, INT16":      {typed{types: int16s(2).types, noSingle: adscodec.CodeServiceNotSupported}, int16s(2), true},
		"an INT16 of four bytes":                   {int16s(4), int16s(4), false},
		"an array of them":                         {int16s(4, 2), int16s(4, 2), true},
		"an array that does not fit":               {int16s(4, 3), int16s(4, 3), false},
		"an array of nothing":                      {int16s(4, 0), int16s(4, 0), false},
		"a type INT16 appears":                     {int16s(2), typed{types: append(int16s(2).types, typeEntry("INT16", "UINT", 18, 2))}, false},
		"a type INT16 disappears":                  {typed{types: append(int16s(2).types, typeEntry("INT16", "UINT", 18, 2))}, int16s(2), false},
		"a type with that name":                    {typed{types: outer(typeEntry("a", "INT16", bigType, 4))}, typed{types: outer(typeEntry("a", "INT16", bigType, 4))}, false},
		"what a pointer points to":                 {typed{types: outer(typeEntry("a", "POINTER TO ST_Y", bigType, 4))}, typed{types: outer(typeEntry("a", "POINTER TO ST_Y", bigType, 4))}, true},
		"a pointer to something else":              {typed{types: outer(typeEntry("a", "POINTER TO ST_Y", bigType, 4))}, typed{types: outer(typeEntry("a", "POINTER TO ST_Z", bigType, 4))}, false},
	} {
		t.Run(name, func(t *testing.T) {
			was, err := defined(t, c.was, structured)
			if err != nil {
				t.Fatal(err)
			}
			now, err := defined(t, c.now, structured)
			if err != nil {
				t.Fatal(err)
			}
			if err := was.sameBytes(now); c.same != (err == nil) || err != nil && !errors.Is(err, ErrStaleTypes) {
				t.Error(err)
			}
		})
	}
}

func TestDefinitionOfSymbol(t *testing.T) {
	text := adscodec.Symbol{Name: "Main.s", Type: "STRING(7)", DataType: 30, Size: 8, Flags: adscodec.SymbolFlagAttributes}
	utf8, latin := text, text
	utf8.Attributes = []adscodec.Attribute{{Name: "TcEncoding", Value: "UTF-8"}}
	latin.Attributes = []adscodec.Attribute{}
	moved := utf8
	moved.Offset, moved.Comment, moved.Flags = 100, "x", moved.Flags|adscodec.SymbolFlagPersistent
	plain := text
	plain.Flags = 0
	was, err := defined(t, typed{}, plain)
	now, err2 := defined(t, typed{flags: adscodec.UploadFlagUTF8Strings}, plain)
	if err := errors.Join(err, err2); err != nil || !errors.Is(was.sameBytes(now), ErrStaleTypes) {
		t.Errorf("another encoding of every STRING: %v, %v", err, was.sameBytes(now))
	}
	for name, c := range map[string]struct {
		was, now adscodec.Symbol
		same     bool
	}{
		"moved":            {utf8, moved, true},
		"another encoding": {utf8, latin, false},
		"not known":        {text, text, false},
	} {
		was, err := defined(t, typed{}, c.was)
		now, err2 := defined(t, typed{}, c.now)
		if errors.Join(err, err2) != nil {
			t.Fatal(err, err2)
		}
		if err := was.sameBytes(now); c.same != (err == nil) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDefinitionFails(t *testing.T) {
	deep := typed{types: append(outer(typeEntry("a", "ST_Y", bigType, 4)), typeEntry("ST_Y", "", bigType, 4, typeEntry("b", "DINT", 3, 4)))}
	at := func(n int, v byte) typed {
		return typed{types: deep.types, version: func(i int) byte {
			if i >= n {
				return v
			}
			return 1
		}}
	}
	// Entries that are small in their answers and large in memory: 14,400 names of an
	// enumeration without a letter take 3 bytes each there. Each of the ten types has
	// a member of the next one, so the client asks for all of them.
	dense := typed{types: outer(typeEntry("a", "T_0", bigType, 4))}
	for i := range 10 {
		e := typeEntry(fmt.Sprintf("T_%d", i), "SINT", 16, 1, typeEntry("m", fmt.Sprintf("T_%d", i+1), bigType, 4))
		e.Enum = make([]adscodec.EnumValue, 14400)
		for j := range e.Enum {
			e.Enum[j].Value = int64(j % 100)
		}
		dense.types = append(dense.types, e)
	}
	for name, c := range map[string]struct {
		p    typed
		opts []Option
		want error
	}{
		"no revision":               {at(0, 0), nil, adscodec.CodeBusy},
		"no revision at the end":    {at(2, 0), nil, adscodec.CodeBusy},
		"another program meanwhile": {at(2, 2), nil, ErrProgramChanged},
		"too many types":            {deep, []Option{WithLimits(Limits{Types: 1})}, ErrLimit},
		"too many bytes":            {deep, []Option{WithLimits(Limits{FrameData: 170})}, ErrLimit},
		"bytes that fit":            {deep, []Option{WithLimits(Limits{FrameData: 400})}, nil},
		"too much memory":           {dense, nil, ErrLimit},
		"memory that fits":          {dense, []Option{WithLimits(Limits{TypeMemory: 64 << 20})}, nil},
		"too little memory":         {deep, []Option{WithLimits(Limits{TypeMemory: 300})}, ErrLimit},
		"no table either":           {typed{types: deep.types, noSingle: adscodec.CodeServiceNotSupported, noTable: true}, nil, adscodec.CodeServiceNotSupported},
		"busy":                      {typed{types: deep.types, noSingle: adscodec.CodeBusy}, nil, adscodec.CodeBusy},
		"malformed":                 {typed{raw: []byte{1, 2, 3}}, nil, ErrInvalidAnswer},
	} {
		if _, err := defined(t, c.p, structured, c.opts...); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Each entry fits a frame, and both together do not.
	if _, err := defined(t, deep, structured, WithLimits(Limits{FrameData: 170})); err == nil || !strings.Contains(err.Error(), "its types have more than 170 bytes") {
		t.Error(err)
	}
	// To ask again would give the same, so a subscription that had one ends.
	run(t, nil, func(t *testing.T, c *Client, d *device) {
		done := make(chan struct{})
		go func() { defer close(done); typed{raw: []byte{1, 2, 3}}.serve(d) }()
		u := &SessionSubscription{first: &definition{}}
		if err := u.same(t.Context(), c.Device(plcAddr), structured); !errors.Is(err, ErrStaleTypes) || !errors.Is(err, ErrInvalidAnswer) {
			t.Error(err)
		}
		_ = c.Close()
		<-done
	})
}

// What the types of one symbol take when they are read one by one, measured with the
// entries that keep the most for their bytes. LIMITATIONS.md has the bounds: a
// definition keeps no more than Limits.TypeMemory, 4 MiB by default, whether the symbol
// is taken or refused, and all that the client allocates until then is at most 8 times
// that limit, 8 MiB and twice the bytes of the answers: see
// TestDefinitionOfEntriesThatAreNotKept for entries of which little is kept. Each kind of entry is served twice: as more types than the limit
// has room for, and as two fewer than were asked for then, which is taken.
func TestDefinitionMemory(t *testing.T) {
	limits := []int{0, 16 << 20}
	if measure.Race { // the bounds are the same formulas, and it is much slower
		limits[1] = 2 << 20
	}
	numbers := make([]adscodec.EnumValue, 14400)
	for j := range numbers {
		numbers[j].Value = int64(j % 100)
	}
	for name, entry := range map[string]func(name, next string) adscodec.DataType{
		"names for a type": func(name, next string) adscodec.DataType {
			return adscodec.DataType{Name: name, Type: next, Size: 2}
		},
		"arrays": func(name, next string) adscodec.DataType {
			return adscodec.DataType{Name: name, Type: next, Size: 2, Dimensions: []adscodec.Dimension{{Length: 1}}}
		},
		"a member": func(name, next string) adscodec.DataType {
			return typeEntry(name, "", bigType, 4, typeEntry("m", next, bigType, 4))
		},
		"attributes": func(name, next string) adscodec.DataType {
			e := typeEntry(name, "", bigType, 4, typeEntry("m", next, bigType, 4))
			e.Attributes = make([]adscodec.Attribute, 16000)
			return e
		},
		"names of numbers": func(name, next string) adscodec.DataType {
			e := typeEntry(name, "SINT", 16, 1, typeEntry("m", next, bigType, 4))
			e.Enum = numbers
			return e
		},
	} {
		for _, limit := range limits {
			asked := 1 << 30 // as many as it asks for
			for _, want := range []error{ErrLimit, nil} {
				got, made, kept, bytes, peak, err := definitionOf(t, entry, asked, limit)
				most := cmp.Or(limit, definitionMemory)
				// Its work is its requests: one for a type, and a type counts for what
				// an entry with nothing in it takes at least.
				steps := most/adscodec.DataType{}.Memory() + 2
				t.Logf("%s, with a limit of %d: %d answers of %d with %d bytes: %d bytes allocated, %d in use at one time (%d looks), %d kept: %v", name, most, got, steps, bytes, made, peak.most, peak.n, kept, err)
				if atOnce := most + definitionAnswers*peak.largest + definitionPeak; peak.most > atOnce || got > steps {
					t.Errorf("%s: %d bytes in use at one time and %d requests, with a limit of %d: the bounds are %d and %d", name, peak.most, got, most, atOnce, steps)
				}
				if !errors.Is(err, want) || (err == nil) != (want == nil) {
					t.Errorf("%s, %d types: %v", name, asked, err)
				}
				if kept > most || made > 8*most+8<<20+definitionAnswers*bytes {
					t.Errorf("%s: %d bytes kept and %d allocated, with a limit of %d", name, kept, made, most)
				}
				if want == nil && 8*kept < most && got > 100 {
					t.Errorf("%s: only %d bytes kept in %d types, with a limit of %d", name, kept, got, most)
				}
				asked = got - 2
			}
		}
	}
}

// definitionOf reads the definition of a symbol whose type names another one, and so
// on for count types, each made by entry. It returns how many types the client asked
// for, with how many bytes of answers, what it allocated and what the definition keeps.
func definitionOf(t *testing.T, entry func(name, next string) adscodec.DataType, count, memory int) (asked, made, kept, bytes int, peak looks, err error) {
	t.Helper()
	var before, after, later runtime.MemStats
	var def definition
	run(t, []Option{WithLimits(Limits{TypeMemory: memory, Types: 1 << 20, FrameData: 1 << 30})}, func(t *testing.T, c *Client, d *device) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				h, err := d.Next()
				if err != nil {
					return
				}
				b, _ := d.Body()
				reply := codeOnly(adscodec.CodeSymbolNotFound)
				if r, err := adscodec.ParseReadRequest(b); h.Command == adscodec.CmdRead && err == nil && r.Group == adscodec.GroupSymbolVersion {
					reply = counted(1)
				}
				if r, err := adscodec.ParseReadWriteRequest(b); h.Command == adscodec.CmdReadWrite && err == nil && r.Group == adscodec.GroupTypeByName {
					var i int
					if _, err := fmt.Sscanf(string(r.Data), "T_%d\x00", &i); err == nil && i < count {
						next := "INT"
						if i+1 < count {
							next = fmt.Sprintf("T_%d", i+1)
						}
						e, err := entry(fmt.Sprintf("T_%d", i), next).Append(nil)
						if err != nil {
							t.Error(err)
						}
						reply = counted(e...)
						if asked++; asked < 64 || asked%16 == 0 {
							peak.look(&before)
						}
						bytes, peak.largest = bytes+len(reply), max(peak.largest, len(reply))
					}
				}
				d.send(answerTo(h), reply)
			}
		}()
		runtime.GC()
		runtime.ReadMemStats(&before)
		def, err = c.Device(plcAddr).define(t.Context(), adscodec.Symbol{Name: "Main.x", Type: "T_0", DataType: bigType, Size: 4})
		runtime.ReadMemStats(&after)
		_ = c.Close()
		<-done
	})
	runtime.GC()
	runtime.ReadMemStats(&later)
	runtime.KeepAlive(def)
	kept = max(int(later.HeapAlloc)-int(before.HeapAlloc), 0)
	peak.most = max(peak.most, kept)
	return asked, int(after.TotalAlloc - before.TotalAlloc), kept, bytes, peak, err
}

// looks is the most memory that was in use when the device of a test looked: before an
// answer, after a collection, so it is what was reachable then, beyond what was before
// the call. The client has all the answers before that one then.
type looks struct {
	most, n int
	largest int // the bytes of the largest answer
}

func (l *looks) look(before *runtime.MemStats) {
	var now runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&now)
	l.most, l.n = max(l.most, int(now.HeapAlloc)-int(before.HeapAlloc)), l.n+1
}

// definitionPeak is what a definition has in use at one time at most while it is read,
// in bytes, beyond Limits.TypeMemory and definitionAnswers times its largest answer.
const definitionPeak = 1 << 20

// The entries that have the most bytes for what is kept of them: comments and methods,
// which say nothing about the bytes of a value and of which nothing is made. The
// symbol is refused for the bytes of its entries, or taken with two entries fewer, and
// what the client allocates until then is bounded by the bytes of the answers.
func TestDefinitionOfEntriesThatAreNotKept(t *testing.T) {
	method := adscodec.Method{Name: "M", Comment: strings.Repeat("c", 900), Parameters: []adscodec.Parameter{{Name: "p", Type: "INT", Size: 2, Comment: strings.Repeat("d", 900)}}}
	methods := make([]adscodec.Method, 12)
	for i := range methods {
		methods[i] = method
	}
	for name, entry := range map[string]func(name, next string) adscodec.DataType{
		"a comment": func(name, next string) adscodec.DataType {
			return adscodec.DataType{Name: name, Type: next, Size: 2, Comment: strings.Repeat("c", 30_000)}
		},
		"methods with comments": func(name, next string) adscodec.DataType {
			e := adscodec.DataType{Name: name, Type: next, Size: 2, Comment: strings.Repeat("c", 6_000), Methods: methods}
			e.Flags |= adscodec.TypeFlagMethods
			return e
		},
		"comments of the names of numbers": func(name, next string) adscodec.DataType {
			e := typeEntry(name, "SINT", 16, 1, typeEntry("m", next, bigType, 4))
			e.Enum = make([]adscodec.EnumValue, 120)
			for i := range e.Enum {
				e.Enum[i] = adscodec.EnumValue{Name: "n", Value: int64(i), Comment: strings.Repeat("c", 250)}
			}
			e.Flags |= adscodec.TypeFlagEnum | adscodec.TypeFlagEnumInfo
			return e
		},
	} {
		const frame = 16 << 20 // Limits.FrameData by default
		var replies [][]byte
		for i, size := 0, 0; size <= frame; i++ {
			e, err := entry(fmt.Sprintf("T_%d", i), fmt.Sprintf("T_%d", i+1)).Append(nil)
			if err != nil {
				t.Fatal(err)
			}
			replies = append(replies, append(make([]byte, ams.HeaderLen), counted(e...)...))
			size += len(e)
		}
		for _, count := range []int{len(replies), len(replies) - 2} {
			var before, after runtime.MemStats
			var peak looks
			bytes, largest := 0, 0
			var err error
			run(t, []Option{WithLimits(Limits{Types: 1 << 20})}, func(t *testing.T, c *Client, d *device) {
				done := make(chan struct{})
				go func() {
					defer close(done)
					for {
						h, err := d.Next()
						if err != nil {
							return
						}
						b, _ := d.Body()
						reply, which := codeOnly(adscodec.CodeSymbolNotFound), -1
						if r, err := adscodec.ParseReadRequest(b); h.Command == adscodec.CmdRead && err == nil && r.Group == adscodec.GroupSymbolVersion {
							reply = counted(1)
						}
						if r, err := adscodec.ParseReadWriteRequest(b); h.Command == adscodec.CmdReadWrite && err == nil && r.Group == adscodec.GroupTypeByName {
							var i int
							if _, err := fmt.Sscanf(string(r.Data), "T_%d\x00", &i); err == nil && i < count {
								which = i
							}
						}
						h = answerTo(h)
						if which < 0 {
							d.send(h, reply)
							continue
						}
						// The answer has room for its header: the device of the test
						// makes nothing for it.
						frame := replies[which]
						h.Length = uint32(len(frame) - ams.HeaderLen)
						h.Append(frame[:0])
						bytes, largest = bytes+int(h.Length), max(largest, int(h.Length))
						if which%4 == 0 {
							peak.look(&before)
						}
						if _, err := d.Write(frame); err != nil {
							return
						}
					}
				}()
				runtime.GC()
				runtime.ReadMemStats(&before)
				_, err = c.Device(plcAddr).define(t.Context(), adscodec.Symbol{Name: "Main.x", Type: "T_0", DataType: bigType, Size: 4})
				runtime.ReadMemStats(&after)
				_ = c.Close()
				<-done
			})
			made, bound := int(after.TotalAlloc-before.TotalAlloc), definitionAnswers*bytes+8*definitionMemory+8<<20
			t.Logf("%s: %d answers with %d bytes: %d bytes allocated of %d (%d %%), %d in use at one time (%d looks): %v", name, min(count, len(replies)), bytes, made, bound, 100*made/bound, peak.most, peak.n, err)
			// Its work is the bytes of the answers that it asks for: no more than the
			// limit of them, and the answer that goes over it.
			if atOnce := definitionMemory + definitionAnswers*largest + definitionPeak; peak.most > atOnce || bytes > frame+largest {
				t.Errorf("%s: %d bytes in use at one time and %d bytes of answers: the bounds are %d and %d", name, peak.most, bytes, atOnce, frame+largest)
			}
			// The names of numbers are kept, and their memory is over before their bytes.
			if refused := count == len(replies) || strings.Contains(name, "numbers"); refused != errors.Is(err, ErrLimit) || !refused && err != nil {
				t.Errorf("%s, %d entries: %v", name, count, err)
			}
			if made > bound {
				t.Errorf("%s: %d bytes allocated for %d bytes of answers, and the bound is %d", name, made, bytes, bound)
			}
		}
	}
}

// definitionAnswers is how many times the bytes of the answers a definition allocates
// at most beyond 8 times Limits.TypeMemory and 8 MiB: an answer is read into memory of
// its own.
const definitionAnswers = 2

// The figures of LIMITATIONS.md for the types of one symbol with the limits of a client
// by default are those of the bounds here.
func TestWorstCaseOfADefinitionIsWhatTheDocumentSays(t *testing.T) {
	limits, err := Limits{}.withDefaults()
	if err != nil {
		t.Fatal(err)
	}
	answers := int64(limits.FrameData) + maxTypeEntry
	figures := map[string]string{
		"bytes of answers":   measure.Count(answers>>10) + " KiB of answers",
		"allocated in all":   measure.MiB(8*definitionMemory + 8<<20 + definitionAnswers*answers),
		"in use at one time": strconv.FormatFloat(float64(definitionMemory+definitionAnswers*maxTypeEntry+definitionPeak)/(1<<20), 'f', 1, 64) + " MiB",
	}
	if strconv.IntSize == 64 { // an entry is smaller where an address has 32 bits
		figures["requests"] = measure.Count(int64(definitionMemory/adscodec.DataType{}.Memory()+2)) + " requests"
	}
	measure.Figures(t, "../LIMITATIONS.md", figures)
}
