// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/measure"
)

// deviceOfNames is a device with a part that has 1000 attributes, a method and a symbol of the
// application.
func deviceOfNames(t *testing.T, opts ...Option) *conn {
	t.Helper()
	s, err := New(ams.Addr{}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	many := make([]adscodec.Attribute, 1000)
	for i := range many {
		many[i] = adscodec.Attribute{Name: fmt.Sprint("a", i), Value: "1"}
	}
	if err := errors.Join(
		s.AddTypes(adscodec.DataType{Name: "ST", DataType: 65, Size: 2, Members: []adscodec.DataType{{Name: "m", Type: "INT", DataType: 2, Size: 2, Attributes: many}},
			Methods: []adscodec.Method{{Name: "Start"}}, Flags: adscodec.TypeFlagMethods}),
		s.AddSymbol(Symbol{Name: "Main.st", Type: "ST"}), s.AddSymbol(Symbol{Name: "Main.\u00c4\u00d6", Type: "INT"}),
		s.HandleSymbol("Main.given", "INT", two(), nil),
	); err != nil {
		t.Fatal(err)
	}
	return newConn(&link{h: s.host, frame: s.cfg.limits.FrameData, ctx: t.Context()}, s, ams.Addr{})
}

func two() Handler {
	return func(context.Context, Request) ([]byte, error) { return make([]byte, 2), nil }
}

// What the server allocates for a name in a request has one bound, whatever the name is:
// found, not found or too long, a symbol, a part, a type or a method, in each code page.
// So the 500 of a sum allocate 8 MiB at most, which is more than they can have in use at a
// time.
func TestBoundsOfRequestedNames(t *testing.T) {
	const perName, items = 16 << 10, 50 // each costs the same: 500 have ten times as much
	of := func(piece string, n int) string { return strings.Repeat(piece, n/len(piece)) }
	names := map[string][]byte{
		"a part with 1000 attributes":          []byte("MAIN.ST.M"),
		"not found, 4096 bytes":                []byte(of("A", 4096)),
		"not found, 4097 bytes":                []byte(of("A", 4097)),
		"not found, 32,000 bytes":              []byte(of("A", 32000)),
		"separators, 4096 bytes":               []byte("MAIN.ST" + of(".A", 4089)),
		"behind the zero byte":                 append([]byte("Main.st\x00"), of("A", 32000)...),
		"a method, 4096 bytes":                 []byte("MAIN.ST#" + of("A", 4088)),
		"a method, 32,000 bytes":               []byte("MAIN.ST#" + of("A", 32000)),
		"a method of 32,000 bytes of instance": []byte(of("A", 32000) + "#Start"),
	}
	for page, more := range map[string]map[string][]byte{
		"1252": {
			"1365 characters, 4095 bytes":   []byte(of("\x80", 1365)),
			"1366 characters, 4098 bytes":   []byte(of("\x80", 1366)),
			"4096 characters, 12,288 bytes": []byte(of("\x80", 4096)),
			"32,000 characters":             []byte(of("\x80", 32000)),
			"capitals":                      []byte(of("\xc4", 2048)),
		},
		"UTF-8": {
			"small letters of fewer bytes": []byte(of("\u212a", 4096)),
			"a capital I with a dot":       []byte(of("\u0130", 4096)),
			"its parts":                    []byte("Main.st" + of(".\u0130", 4089)),
			"32,000 bytes":                 []byte(of("\u212a", 32000)),
			"no text":                      []byte(of("\x80", 32000)),
		},
	} {
		var opts []Option
		if page == "UTF-8" {
			opts = append(opts, WithUTF8Names())
		}
		c := deviceOfNames(t, opts...)
		for _, set := range []map[string][]byte{names, more} {
			for what, raw := range set {
				for _, group := range []uint32{adscodec.GroupTypeByName, adscodec.GroupHandleByName, adscodec.GroupValueByName, adscodec.GroupInfoByName} {
					look := func() any {
						for range items { // as sumItems and sumItem do
							_, _ = c.external(adscodec.CmdReadWrite, group, 0, raw)
							if o, own := c.readWriteOwn(adscodec.ReadWriteRequest{Group: group, ReadLength: 2, Data: raw}); !own || o.add == nil && o.code == adscodec.CodeOK {
								t.Fatalf("%s: %v", what, o.code)
							}
						}
						return nil
					}
					look() // makes what is made once
					if got := measure.Sum(look); got.Allocated > items*perName {
						t.Errorf("%s, %s, %#x: %d bytes for each name, want at most %d", page, what, group, got.Allocated/items, perName)
					} else if testing.Verbose() {
						t.Logf("%s, %s, %#x: %d", page, what, group, got.Allocated/items)
					}
				}
			}
		}
	}
}

// A name that is longer than any that the table has costs nothing: it is measured in the
// bytes of the request. One of the longest is found, by its own length in characters.
func TestNamesAtAndOverTheirLength(t *testing.T) {
	const capital, small = "\u00c4", "\u00e4" // one byte in Windows-1252
	for _, utf := range []bool{false, true} {
		var opts []Option
		if utf {
			opts = append(opts, WithUTF8Names())
		}
		c := deviceOfNames(t, opts...)
		s, page := c.s, c.s.table.page
		symbol, typ, method := "S"+strings.Repeat(small, 4999), "T"+strings.Repeat(small, 5999), "M"+strings.Repeat(small, 4499)
		given := "G" + strings.Repeat(small, 4699)
		if err := errors.Join(s.AddTypes(adscodec.DataType{Name: typ, DataType: 65, Size: 2, Methods: []adscodec.Method{{Name: method}}, Flags: adscodec.TypeFlagMethods}),
			s.AddSymbol(Symbol{Name: symbol, Type: typ}), s.HandleSymbol(given, "INT", two(), nil)); err != nil {
			t.Fatal(err)
		}
		for _, x := range []struct {
			group uint32
			name  string
			found bool
		}{
			{adscodec.GroupInfoByName, symbol, true},
			{adscodec.GroupInfoByName, "s" + strings.Repeat(capital, 4999), true},
			{adscodec.GroupInfoByName, symbol + small, false},
			{adscodec.GroupInfoByName, given, true},
			{adscodec.GroupInfoByName, given + small, false},
			{adscodec.GroupInfoByName, symbol + "#" + method, false},
			{adscodec.GroupHandleByName, symbol + "#" + method, true},
			{adscodec.GroupHandleByName, symbol + small + "#" + method, false},
			{adscodec.GroupHandleByName, symbol + "#" + method + small, false},
			{adscodec.GroupHandleByName, "Main.st#start", true},
			{adscodec.GroupTypeByName, typ, true},
			{adscodec.GroupTypeByName, "\u00a0INT", true},
			{adscodec.GroupTypeByName, typ + small, false},
		} {
			raw, err := page.EncodeName(x.name)
			if err != nil {
				t.Fatal(err)
			}
			o, own := c.readWriteOwn(adscodec.ReadWriteRequest{Group: x.group, ReadLength: 4, Data: raw})
			if !own || (o.code == adscodec.CodeOK) != x.found {
				t.Errorf("%#x, %.8q of %d bytes: %v, want it found: %t", x.group, x.name, len(raw), o.code, x.found)
			}
		}
		raw, _ := page.EncodeName(typ + small)
		for _, group := range []uint32{adscodec.GroupTypeByName, adscodec.GroupHandleByName, adscodec.GroupValueByName} {
			if n := testing.AllocsPerRun(10, func() {
				_, _ = c.external(adscodec.CmdReadWrite, group, 0, raw)
				c.readWriteOwn(adscodec.ReadWriteRequest{Group: group, ReadLength: 4, Data: raw})
			}); n != 0 {
				t.Errorf("%#x: %v allocations for a name of one character too many", group, n)
			}
		}
		if v, _ := c.external(adscodec.CmdReadWrite, adscodec.GroupValueByName, 0, []byte("Main.GIVEN\x00")); v == nil {
			t.Error("the symbol of the application is not found")
		}
	}
}

// A handle of a method counts with its name against the limit of memory, until it is
// released or its client is gone. Handles of symbols have no name.
func TestMemoryOfMethodHandles(t *testing.T) {
	const each = 256 + len("Main.st")
	c := deviceOfNames(t, WithLimits(Limits{Memory: 10*each + each/2}))
	open := func(name string) (uint32, adscodec.ReturnCode) {
		o, _ := c.readWriteOwn(adscodec.ReadWriteRequest{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte(name)})
		if o.code != adscodec.CodeOK {
			return 0, o.code
		}
		return binary.LittleEndian.Uint32(o.add(nil)), o.code
	}
	held := func(want int) {
		t.Helper()
		if n := c.h.memory.Load(); n != int64(want) {
			t.Errorf("%d bytes held, want %d", n, want)
		}
	}
	open("Main.st")
	held(0)
	var last uint32
	for range 10 {
		handle, code := open("Main.st#Start")
		if last = handle; code != adscodec.CodeOK {
			t.Fatal(code)
		}
	}
	held(10 * each)
	if _, code := open("Main.st#Start"); code != adscodec.CodeNoMemory || c.link.handles.Load() != 11 {
		t.Errorf("one more: %v, %d handles", code, c.link.handles.Load())
	}
	if code, _ := c.writeOwn(ams.Header{}, adscodec.WriteRequest{Group: adscodec.GroupReleaseHandle, Data: binary.LittleEndian.AppendUint32(nil, last)}); code != adscodec.CodeOK {
		t.Error(code)
	}
	held(9 * each)
	c.end()
	held(0)
	if _, code := open("Main.st#Start"); code != adscodec.CodeNoMoreHandles {
		t.Errorf("after the end: %v", code)
	}
	held(0)
}

// What the handles of methods of one connection keep, with names of parts of a symbol that
// are as short and as long as they can be, is what is counted for them, within a quarter.
// Where an address has 32 bits they keep less: up to half of it.
func TestMethodHandlesTakeWhatIsCounted(t *testing.T) {
	for _, letters := range []int{1, 4000} {
		c := deviceOfNames(t)
		member := strings.Repeat("m", letters)
		if err := errors.Join(c.s.AddTypes(adscodec.DataType{Name: "OUTER", DataType: 65, Size: 2, Members: []adscodec.DataType{{Name: member, Type: "ST", DataType: 65, Size: 2}}}),
			c.s.AddSymbol(Symbol{Name: "Main.o", Type: "OUTER"})); err != nil {
			t.Fatal(err)
		}
		request := adscodec.ReadWriteRequest{Group: adscodec.GroupHandleByName, ReadLength: 4, Data: []byte("Main.o." + member + "#Start")}
		c.readWriteOwn(request) // makes the shapes
		c.end()
		c.handles = map[uint32]target{}
		before := live()
		for range c.h.cfg.limits.Handles {
			if o, _ := c.readWriteOwn(request); o.code != adscodec.CodeOK {
				t.Fatal(o.code)
			}
		}
		kept, counted := more(before), uint64(c.h.memory.Load())
		t.Logf("%d handles of a name of %d bytes: %d bytes kept, %d counted", len(c.handles), len("Main.o.")+letters, kept, counted)
		spare := kept / 4
		if strconv.IntSize == 32 {
			spare = kept
		}
		if kept > counted+counted/4 || counted > kept+spare {
			t.Errorf("names of %d bytes: %d bytes kept, %d counted", len("Main.o.")+letters, kept, counted)
		}
		c.end()
	}
}
