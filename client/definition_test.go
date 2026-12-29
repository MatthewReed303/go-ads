// SPDX-License-Identifier: MIT

package client

import (
	"cmp"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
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

// What the types of one symbol take when they are read one by one, measured with
// entries that are as large in memory for their bytes as an entry can be: 14,400 names
// of an enumeration without a letter in an answer of 43 KB. LIMITATIONS.md has the
// bound: a definition keeps no more than Limits.TypeMemory, 4 MiB by default, and a
// symbol with more is refused with the entry that is too much, which no answer makes
// larger than 2 MiB. Measured with go1.27.5 on darwin/arm64: 40 such entries keep
// 41.7 MB, about 1.0 MB each, where the estimate counts 1.4 MB; with the default the
// fifth answer is refused, after 173 KB of answers, with 3.1 MB kept.
func TestDefinitionMemory(t *testing.T) {
	const entries = 40
	answers := map[string][]byte{}
	one := func(name, next string) {
		e := typeEntry(name, "SINT", 16, 1, typeEntry("m", next, bigType, 4))
		e.Enum = make([]adscodec.EnumValue, 14400)
		for j := range e.Enum {
			e.Enum[j].Value = int64(j % 100)
		}
		b, err := e.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		answers[name+"\x00"] = counted(b...)
	}
	first, _ := typeEntry("ST_X", "", bigType, 4, typeEntry("a", "T_0", bigType, 4)).Append(nil)
	answers["ST_X\x00"] = counted(first...)
	for i := range entries {
		one(fmt.Sprintf("T_%d", i), fmt.Sprintf("T_%d", i+1))
	}
	for name, tt := range map[string]struct {
		memory int   // Limits.TypeMemory
		want   error // of define
	}{
		"the default": {0, ErrLimit},
		"64 MiB":      {64 << 20, nil},
		"16 MiB":      {16 << 20, ErrLimit},
	} {
		var asked, received int
		var before, after, later runtime.MemStats
		var def definition
		var err error
		run(t, []Option{WithLimits(Limits{TypeMemory: tt.memory})}, func(t *testing.T, c *Client, d *device) {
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
						if a, ok := answers[string(r.Data)]; ok {
							reply = a
							asked++
							received += len(a)
						}
					}
					d.send(answerTo(h), reply)
				}
			}()
			runtime.GC()
			runtime.ReadMemStats(&before)
			def, err = c.Device(plcAddr).define(t.Context(), structured)
			runtime.ReadMemStats(&after)
			_ = c.Close()
			<-done
		})
		runtime.GC()
		runtime.ReadMemStats(&later)
		limit := cmp.Or(tt.memory, definitionMemory)
		made, kept := int(after.TotalAlloc-before.TotalAlloc), max(int(later.HeapAlloc)-int(before.HeapAlloc), 0)
		t.Logf("%s: %d answers with %d bytes: %d bytes allocated, %d kept in %d types, limit %d: %v", name, asked, received, made, kept, len(def.types), limit, err)
		if !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
			t.Errorf("%s: %v", name, err)
		}
		if kept > limit || tt.want == nil && len(def.types) != entries+1 {
			t.Errorf("%s: %d bytes kept in %d types, with a limit of %d", name, kept, len(def.types), limit)
		}
		// Refused with the entry that is too much: no more was asked for. All that the
		// client allocated until then, most of it while it decoded and gone again, is
		// within 6 times the limit and that entry: the entries here take 5.4 times in
		// allocations what they keep.
		const entry = 2 << 20
		if tt.want != nil && (received > limit/8 || made > 6*(limit+entry)) {
			t.Errorf("%s: %d bytes of answers and %d bytes allocated before it was refused, with a limit of %d", name, received, made, limit)
		}
		runtime.KeepAlive(def)
	}
}
