// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
	"github.com/otfabric/go-ads/internal/measure"
	"github.com/otfabric/go-ads/secure"
)

// While an answer is offered to the client, the request holds no memory any more: only
// the answer does, and a handler that has not ended. Nobody takes the answer from the
// queue here, so what is held then is what a client meets with its next request.
func TestMemoryBeforeAnswer(t *testing.T) {
	const body, answer = 64, 100
	for name, c := range map[string]struct {
		fn     Handler
		code   adscodec.ReturnCode
		offers int64 // bytes held while the answer is offered
		late   bool  // the handler goes on after the time limit
	}{
		"data":     {func(context.Context, Request) ([]byte, error) { return make([]byte, answer), nil }, adscodec.CodeOK, answer, false},
		"error":    {func(context.Context, Request) ([]byte, error) { return nil, adscodec.CodeInvalidData }, adscodec.CodeInvalidData, 0, false},
		"panic":    {func(context.Context, Request) ([]byte, error) { panic("handler") }, adscodec.CodeDeviceError, 0, false},
		"too long": {func(context.Context, Request) ([]byte, error) { return make([]byte, answer+1), nil }, adscodec.CodeDeviceError, 0, false},
		"timeout":  {nil, adscodec.CodeDeviceTimeout, body, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newTest(t, WithHandlerTimeout(time.Second))
				k := newConn(&link{h: s.host, frame: s.cfg.limits.FrameData, ctx: t.Context(), out: make(chan outFrame)}, s, ams.Addr{})
				finish := make(chan struct{})
				fn := c.fn
				if c.late {
					fn = func(context.Context, Request) ([]byte, error) { <-finish; return make([]byte, answer), nil }
				}
				if !s.reserve(body) {
					t.Fatal("no memory")
				}
				h := ams.Header{Command: adscodec.CmdRead, Length: body}
				if !k.handle(h, fn, adscodec.CodeInvalidAccess, false, Request{ReadLength: answer}) {
					t.Fatal("the request was not taken")
				}
				if c.late {
					synctest.Wait()
					if n := s.memory.Load(); n != body {
						t.Errorf("%d bytes while the handler runs, want %d", n, body)
					}
					time.Sleep(time.Second)
				}
				synctest.Wait()
				if n := s.memory.Load(); n != c.offers {
					t.Errorf("%d bytes while the answer is offered, want %d", n, c.offers)
				}
				f := <-k.out
				if code := adscodec.ReturnCode(binary.LittleEndian.Uint32(f.b[ams.HeaderLen:])); code != c.code || f.reserved != c.offers && !c.late {
					t.Errorf("%v, %d bytes reserved", code, f.reserved)
				}
				k.drop(f)
				synctest.Wait()
				if c.late {
					if n, slots := s.memory.Load(), len(s.handlers); n != body || slots != 1 {
						t.Errorf("%d bytes and %d handlers after the answer, want %d and 1", n, slots, body)
					}
					close(finish)
					synctest.Wait()
				}
				if n, slots := s.memory.Load(), len(s.handlers); n != 0 || slots != 0 || s.stats.late.Load() != 0 != c.late {
					t.Errorf("%d bytes, %d handlers and %d late in the end", n, slots, s.stats.late.Load())
				}
			})
		})
	}
}

// A name that the code page of the table cannot write is an error code for the client, for
// each answer that has names.
func TestNamesThatCannotBeWritten(t *testing.T) {
	s, err := New(ams.Addr{}, WithUTF8Names())
	if err != nil {
		t.Fatal(err)
	}
	part := adscodec.DataType{Name: "m", Type: "\u4e2d", Size: 2}
	if err := errors.Join(s.AddTypes(adscodec.DataType{Name: "ST", Size: 2, Members: []adscodec.DataType{part}}),
		s.AddSymbol(Symbol{Name: "Main.x", Type: "\u4e2d", Size: 2})); err != nil {
		t.Fatal(err)
	}
	s.table.page = adscodec.CodePageASCII // as if the table had taken them
	c := newConn(&link{h: s.host, frame: s.cfg.limits.FrameData, ctx: t.Context()}, s, ams.Addr{})
	for group, name := range map[uint32]string{adscodec.GroupTypeByName: "ST", adscodec.GroupInfoByNameEx: "Main.x", adscodec.GroupHandleByName: "Main.x"} {
		o, own := c.readWriteOwn(adscodec.ReadWriteRequest{Group: group, ReadLength: 100, Data: []byte(name)})
		if !own || o.code != adscodec.CodeDeviceError {
			t.Errorf("%#x: %v", group, o.code)
		}
	}
	if len(c.handles) != 0 || c.link.handles.Load() != 0 {
		t.Error("a handle was given")
	}
	// Nor is a byte that the code page does not have a name.
	if o, own := c.readWriteOwn(adscodec.ReadWriteRequest{Group: adscodec.GroupInfoByName, ReadLength: 12, Data: []byte("Main.x\x80")}); !own || o.code != adscodec.CodeSymbolNotFound {
		t.Errorf("a byte that is no text: %v", o.code)
	}
}

// The search for the symbol that a name begins with looks only where a symbol of the table
// can end: a long name with many dots costs what a short one costs.
func TestLongNamesCostLittle(t *testing.T) {
	s, err := New(ams.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(s.AddSymbol(Symbol{Name: "Main.rw", Type: "INT", Writable: true}), s.AddSymbol(Symbol{Name: "Main.p", Type: "POINTER TO INT", Size: 8}),
		s.AddTypes(adscodec.DataType{Name: "ST", Size: 2, Members: []adscodec.DataType{{Name: "m", Type: "INT", Size: 2}}}),
		s.AddSymbol(Symbol{Name: "Main.st", Type: "ST"}), s.SetPointer("Main.p", "Main.rw")); err != nil {
		t.Fatal(err)
	}
	// Upper case, so that each look at the table has to make a string.
	long := "MAIN.RW" + strings.Repeat(".A", (maxMemberName-7)/2)
	other := "X" + strings.Repeat(".A", (maxMemberName-1)/2)
	t.Run("the names are found as before", func(t *testing.T) {
		for name, want := range map[string]bool{"MAIN.ST.M": true, "Main.st.m": true, "Main.p^": true, "Main.st.x": false, long: false, other: false, "Main.st.m" + strings.Repeat(" ", maxMemberName): false} {
			s.table.mu.RLock()
			_, found := s.table.findLocked(name)
			s.table.mu.RUnlock()
			if found != want {
				t.Errorf("%.20q: found %t", name, found)
			}
		}
	})
	for _, name := range []string{long, other} {
		looks := testing.AllocsPerRun(10, func() {
			s.table.mu.RLock()
			defer s.table.mu.RUnlock()
			s.table.findLocked(name)
		})
		if looks > 40 {
			t.Errorf("%.10q...: %v allocations for one name of %d bytes", name, looks, len(name))
		}
	}
}

// The symbol that a name begins with is found in one pass over the name: one look for
// each piece between separators, however long and however many the names of the symbols
// are. A name in a request has at most maxMemberName bytes, so that is the most looks.
func TestNameLookupIsOnePass(t *testing.T) {
	build := func(more ...string) *Server {
		s, err := New(ams.Addr{})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range append([]string{"Main.rw", "Main.sub.x", ".global", "Main.list[1]", "Main.p^"}, more...) {
			if err := s.AddSymbol(Symbol{Name: name, Type: "INT"}); err != nil {
				t.Fatalf("%.20q: %v", name, err)
			}
		}
		return s
	}
	longest := "L" + strings.Repeat("x", MaxNameLength-1)
	deep := "D" + strings.Repeat(".a", 2000)
	small, large := build(), build(longest, deep, longest[:MaxNameLength-2]+".y")
	if err := small.AddSymbol(Symbol{Name: longest + "x", Type: "INT"}); err == nil {
		t.Error("a symbol name of one byte more than the length field can say")
	}
	if err := small.AddTypes(adscodec.DataType{Name: longest + "x", Size: 2}); err == nil {
		t.Error("such a type name")
	}
	if err := small.AddTypes(adscodec.DataType{Name: "T", Size: 2, Members: []adscodec.DataType{{Name: longest + "x", Type: "INT", Size: 2}}}); err == nil {
		t.Error("such a member name")
	}
	// The way that looks at every end: what the one pass has to agree with.
	reference := func(tb *table, name, seps string, itself bool) (int, int, bool) {
		for end := len(name); end > 0; end-- {
			if end == len(name) && !itself || end < len(name) && strings.IndexByte(seps, name[end]) < 0 {
				continue
			}
			if i, ok := tb.byName[strings.ToLower(name[:end])]; ok {
				return i, end, true
			}
		}
		return 0, 0, false
	}
	asked := []string{
		"MAIN.RW", "main.rw.X.y", "Main.SUB.x.y", "Main.sub", "Main.rw[3]", "Main.rwx", ".GLOBAL.a", "Main.list[1].a", "Main.list[1]", "Main.p^.x", "Main.p^", "Main", "", ".", "x..y", "ÄB.c",
		"D" + strings.Repeat(".A", (maxMemberName-1)/2),       // the deepest symbol, and on behind it
		strings.Repeat(".", maxMemberName),                    // as many pieces as a name can have
		"MAIN.RW" + strings.Repeat(".A", (maxMemberName-7)/2), // a short symbol with a long rest
		longest[:maxMemberName], strings.ToUpper(longest), longest[:MaxNameLength-2] + ".Y.z",
	}
	most := 0
	for _, name := range asked {
		for _, seps := range []string{".[", ".[^"} {
			for _, itself := range []bool{false, true} {
				for _, s := range []*Server{small, large} {
					tb := &s.table
					i, end, found, probes := tb.names.longest(name, seps, itself)
					if wi, wend, wfound := reference(tb, name, seps, itself); found != wfound || found && (i != wi || end != wend) {
						t.Errorf("%.20q, %q, %t: symbol %d to %d, %t; want %d to %d, %t", name, seps, itself, i, end, found, wi, wend, wfound)
					}
					if limit := strings.Count(name, ".") + strings.Count(name, "[") + strings.Count(name, "^") + 1; probes > limit {
						t.Errorf("%.20q: %d looks for %d pieces", name, probes, limit)
					}
					if len(name) <= maxMemberName {
						most = max(most, probes)
					}
				}
			}
		}
	}
	// Measured: the name of nothing but dots has the most pieces, and stops at the first;
	// the deepest symbol is followed for all its 2001 pieces and one more.
	if most != 2002 || most > maxMemberName {
		t.Errorf("%d looks at most for a name of %d bytes", most, maxMemberName)
	}
	// The names of the symbols do not change what a name costs that is none of them.
	for _, name := range []string{"MAIN.RW" + strings.Repeat(".A", (maxMemberName-7)/2), strings.Repeat(".", maxMemberName), "Lx.y.z"} {
		_, _, _, a := small.table.names.longest(name, ".[", false)
		_, _, _, b := large.table.names.longest(name, ".[", false)
		if a != b || a > 3 {
			t.Errorf("%.20q: %d looks, and %d with long symbol names", name, a, b)
		}
	}
	// A name that was taken back leaves nothing.
	var n names
	n.add("a.b[1]", 1)
	n.add("a.b", 2)
	if b := n.behind("a").behind(".b"); n.remove("a.x") || n.remove("a.b[1]") || !b.ends || b.only != nil || b.more != nil {
		t.Error("the longer name")
	}
	if !n.remove("a.b") || n.only != nil || n.more != nil {
		t.Error("the shorter name")
	}
	// A piece has one piece behind it in itself, up to fewNames in a list and more in a map,
	// which go with the last one of them.
	for _, count := range []int{1, 2, 3, fewNames, fewNames + 1, 3 * fewNames} {
		all := make([]string, count)
		for i := range all {
			all[i] = fmt.Sprint("a.b", i)
			n.add(all[i], i)
			n.add(all[i], i) // twice is once
		}
		a := n.behind("a")
		switch {
		case a.behind(".x") != nil, n.behind("b0") != nil, n.more != nil:
			t.Errorf("%d: a piece that no name has", count)
		case count == 1 && (a.only == nil || a.more != nil), count > 1 && (a.only != nil || len(a.more.few)+len(a.more.many) != count),
			count > 1 && (count > fewNames) != (a.more.few == nil), count > 1 && cap(a.more.few) != len(a.more.few):
			t.Errorf("%d: %+v, %+v", count, a, a.more)
		}
		for i, name := range all {
			if at, end, found, _ := n.longest(name+".x", ".", false); !found || at != i || end != len(name) {
				t.Errorf("%d: %s is not found", count, name)
			}
		}
		for i, name := range all {
			if last := i == count-1; n.remove(name) != last {
				t.Errorf("%d, after %s: nothing left is %t", count, name, !last)
			}
			if _, _, found, _ := n.longest(name, "", true); found {
				t.Errorf("%d: %s is found when it is taken back", count, name)
			}
		}
		if n.only != nil || n.more != nil || a.only != nil || a.more != nil {
			t.Errorf("%d: something is left", count)
		}
	}
}

// inName is the name of a structure in a structure of chain: so long that a name with
// all the steps that a name has is nearly as long as a name can be.
var inName = "in" + strings.Repeat("x", 120)

// chain is a server with a structure whose pointer points to itself: of some members, the
// pointer last, and with a type name of some length. The types below it are 40 structures,
// one in the other.
func chain(t *testing.T, members, typeName int) *Server {
	t.Helper()
	s, err := New(ams.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	node := "ST_" + strings.Repeat("N", typeName-3)
	types := make([]adscodec.DataType, 0, 42)
	for i := range 40 {
		inner := adscodec.DataType{Name: "v", Type: "LINT", Size: 8}
		if i > 0 {
			inner = adscodec.DataType{Name: inName, Type: fmt.Sprint("ST_In", i-1), Size: 8}
		}
		types = append(types, adscodec.DataType{Name: fmt.Sprint("ST_In", i), Size: 8, Members: []adscodec.DataType{inner}})
	}
	list := make([]adscodec.DataType, 0, members)
	for i := range members - 3 {
		list = append(list, adscodec.DataType{Name: fmt.Sprint("pad", i), Type: "LINT", Size: 8, Offset: uint32(24 + 8*i)})
	}
	list = append(list, adscodec.DataType{Name: "deep", Type: "ST_In39", Size: 8, Offset: 16}, adscodec.DataType{Name: "v", Type: "LINT", Size: 8, Offset: 8},
		adscodec.DataType{Name: "next", Type: "POINTER TO " + node, Size: 8})
	types = append(types, adscodec.DataType{Name: node, Size: uint32(8 * members), Members: list})
	if err := errors.Join(s.AddTypes(types...), s.AddSymbol(Symbol{Name: "Main.n", Type: node}), s.SetPointer("Main.n.next", "Main.n")); err != nil {
		t.Fatal(err)
	}
	return s
}

// cost returns what one lookup of a name allocates, and how many shapes of types it made.
func cost(t *testing.T, s *Server, name string) (allocations float64, bytes uint64, shapes int) {
	t.Helper()
	if _, found := s.table.find(name); !found {
		t.Fatalf("%.40q is not found", name)
	}
	before := s.table.shapes.made
	bytes = math.MaxUint64
	for range 5 { // another goroutine of the tests can allocate meanwhile
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		s.table.find(name)
		runtime.ReadMemStats(&b)
		bytes = min(bytes, b.TotalAlloc-a.TotalAlloc)
	}
	allocations = testing.AllocsPerRun(20, func() { s.table.find(name) })
	return allocations, bytes, s.table.shapes.made - before
}

// A step along a name costs the same whatever the type is that it goes through: the
// members of a type are looked through and the name of a type is read when the shape of the
// type is made, once, and never for a step.
func TestStepCostsTheSameForEachType(t *testing.T) {
	name := "Main.n" + strings.Repeat(".NEXT^", maxPointers) + ".v"
	allocations, bytes, _ := cost(t, chain(t, 3, 7), name)
	// Measured: 3 allocations and 240 bytes for the 16 pointers and 33 steps of the name.
	if allocations > 40 || bytes > 2048 {
		t.Errorf("%v allocations and %d bytes for a name of %d steps", allocations, bytes, 2*maxPointers+1)
	}
	for _, c := range []struct{ members, typeName int }{{1000, 7}, {3, 60_000}, {1000, 60_000}} {
		a, b, shapes := cost(t, chain(t, c.members, c.typeName), name)
		if a != allocations || b != bytes || shapes != 0 {
			t.Errorf("%d members and a type name of %d bytes: %v allocations, %d bytes and %d shapes made, want %v, %d and 0 as with 3 members and 7 bytes",
				c.members, c.typeName, a, b, shapes, allocations, bytes)
		}
	}
}

// A name leads over maxSteps parts and maxPointers pointers at most, so what a name can
// cost does not grow with its length alone, and a request costs no more than its names
// together.
func TestStepsOfNameHaveLimit(t *testing.T) {
	s := chain(t, 3, 7)
	round := strings.Repeat(".next^", maxPointers)
	deep := ".deep" + strings.Repeat("."+inName, maxSteps-2*maxPointers-1) // with .deep: all the steps that are left
	for name, want := range map[string]bool{
		"Main.n" + round + ".v":                true,
		"Main.n" + round + ".next":             true,
		"Main.n" + round + ".next^":            false, // one pointer more
		"Main.n" + round + ".next^.v":          false,
		"Main.n" + round + deep:                true,
		"Main.n" + round + deep + "." + inName: false, // one step more
	} {
		if _, found := s.table.find(name); found != want {
			t.Errorf("%d bytes, %.20q with %q at the end: found %t", len(name), name, name[len(name)-9:], found)
		}
	}
	// The name that costs most: all steps, all pointers, and nearly as long as a name can be.
	worst := "Main.n" + round + deep
	if len(worst) < maxMemberName*9/10 || len(worst) > maxMemberName {
		t.Fatalf("the name has %d bytes", len(worst))
	}
	// Measured: 2 allocations and 8192 bytes for a name of 3920 bytes in capitals: the name in
	// small letters, and the name as it is put together and returned. The limit is four times the longest
	// name, 16 KiB, so a sum of 500 names, the most that a request has, allocates 8 MiB at
	// most to find them. TestNameCostsItsLengthOnce has the names without pointers.
	for _, asked := range []string{worst, strings.ToUpper(worst)} {
		if allocations, bytes, shapes := cost(t, s, asked); allocations > 80 || bytes > 4*maxMemberName || shapes != 0 {
			t.Errorf("the name that costs most, %.6q: %v allocations, %d bytes, %d shapes", asked, allocations, bytes, shapes)
		}
	}
}

// nest is a server with structures in structures, as deep as types can be. Each has the
// next one as its member, and with arrays as the one element of an array that is its
// member, so that a name takes two steps for each. It returns the path from the symbol to
// the innermost structure, whose member is v.
func nest(t *testing.T, symbol, member string, arrays, pointers bool) (*Server, string) {
	t.Helper()
	for levels := 64; levels > 0; levels-- {
		s, err := New(ams.Addr{})
		if err != nil {
			t.Fatal(err)
		}
		types := []adscodec.DataType{{Name: "ST_0", Size: 8, Members: []adscodec.DataType{{Name: "v", Type: "LINT", Size: 8}}}}
		path := ""
		for i := 1; i < levels; i++ {
			inner := fmt.Sprint("ST_", i-1)
			if arrays {
				array := "ARRAY [0..0] OF " + inner
				types = append(types, adscodec.DataType{Name: array, Type: inner, DataType: 65, Size: 8, Dimensions: []adscodec.Dimension{{Length: 1}}})
				inner, path = array, path+"."+member+"[0]"
			} else {
				path += "." + member
			}
			types = append(types, adscodec.DataType{Name: fmt.Sprint("ST_", i), Size: 8, Members: []adscodec.DataType{{Name: member, Type: inner, Size: 8}}})
		}
		if s.AddTypes(types...) != nil {
			continue // deeper than types go
		}
		err = errors.Join(s.AddSymbol(Symbol{Name: symbol, Type: fmt.Sprint("ST_", levels-1)}), s.AddSymbol(Symbol{Name: "Main.p", Type: "POINTER TO LINT", Size: 8}))
		if pointers {
			err = errors.Join(err, s.SetPointer("Main.p", symbol))
		}
		if err != nil {
			t.Fatal(err)
		}
		return s, path
	}
	t.Fatal("no types")
	return nil, ""
}

// What a name costs does not grow with its steps times its length, with pointers on its
// way and without: the name of what is found is put together once. The names here are
// as long as a name can be and have the steps that the types allow, over members, over
// elements and over both, in the letters of the table and in capitals.
func TestNameCostsItsLengthOnce(t *testing.T) {
	const perName = 4 * maxMemberName // as in LIMITATIONS.md
	long := func(n int) string { return strings.Repeat("x", n) }
	for _, c := range []struct {
		title          string
		symbol, member string
		arrays         bool
	}{
		{"members with long names", "Main.s", "m" + long(60), false},
		{"members behind a long symbol", "Main." + long(3900), "m", false},
		{"elements and members with long names", "Main.s", "m" + long(183), true},
		{"elements and members behind a long symbol", "Main." + long(3900), "m", true},
		{"members with letters of two bytes", "Main.s", strings.Repeat("é", 30), false},
	} {
		for _, pointers := range []bool{false, true} {
			s, path := nest(t, c.symbol, c.member, c.arrays, pointers)
			name := c.symbol + path + ".v"
			if len(name) < maxMemberName*9/10 || len(name) > maxMemberName {
				t.Fatalf("%s: the name has %d bytes", c.title, len(name))
			}
			e, found := s.table.find(name)
			if !found || e.Name != name || e.Type != "LINT" {
				t.Fatalf("%s: found %t, %.20q of %s", c.title, found, e.Name, e.Type)
			}
			for kind, asked := range map[string]string{"as in the table": name, "in capitals": strings.ToUpper(name)} {
				if upper, _ := s.table.find(asked); upper.Name != name {
					t.Fatalf("%s, %s: %.20q", c.title, kind, upper.Name)
				}
				allocations, bytes, shapes := cost(t, s, asked)
				var a, b runtime.MemStats
				runtime.ReadMemStats(&a)
				for range 500 { // a sum has that many names at most
					s.table.find(asked)
				}
				runtime.ReadMemStats(&b)
				sum := b.TotalAlloc - a.TotalAlloc
				// Measured, at most: 65 allocations and 12,224 bytes for a name over 64
				// members with letters of two bytes, and 6,112,000 bytes for 500.
				if allocations > 100 || bytes > perName || sum > 500*perName || shapes != 0 {
					t.Errorf("%s, pointers %t, %s: %d bytes for a name of %d and %d for 500 of them, want at most %d and %d; %d shapes", c.title, pointers, kind, bytes, len(name), sum, perName, 500*perName, shapes)
				}
			}
			for kind, asked := range map[string]string{"nothing at the last step": c.symbol + path + ".w", "a step behind the last": name + ".v"} {
				if _, found := s.table.find(asked); found {
					t.Fatalf("%s, %s: found", c.title, kind)
				}
				var a, b runtime.MemStats
				runtime.ReadMemStats(&a)
				for range 500 {
					s.table.find(asked)
				}
				runtime.ReadMemStats(&b)
				if sum := b.TotalAlloc - a.TotalAlloc; sum > 500*perName {
					t.Errorf("%s, pointers %t, %s: %d bytes for 500 names, want at most %d", c.title, pointers, kind, sum, 500*perName)
				}
			}
		}
	}
}

// A table with pointers goes over a name once, also when the name leads over none: what
// it finds then is what a table without pointers finds, and it finds nothing where that
// one finds nothing.
func TestNameWithoutPointerIsFoundOnce(t *testing.T) {
	s := chain(t, 3, 7)
	if !s.table.points {
		t.Fatal("no pointer is set")
	}
	names := []string{"Main.n", "Main.n.v", "MAIN.N.V", "Main.n.deep", "main.n.Deep." + inName, "Main.n.next", "Main.n.x", "Main.n.v.x", "Main.n[0]", "Main.n.v[0]",
		"Main.n.", "Main.n..v", "Main.n.v]", "Main.n.deep[", "Main.n.dee", "Main.nn", "Main", "", ".v", "Main.n.x^.v", "Main.n.x.next^", "Main.n.deep." + inName + "." + strings.ToUpper(inName)}
	for _, name := range names {
		direct, exact := s.table.byName[strings.ToLower(name)]
		e, followed, found := s.table.follow(name)
		if followed {
			t.Fatalf("%q leads over a pointer", name)
		}
		want, wantFound := s.table.member(name)
		if exact {
			want, wantFound = s.table.entries[direct], true
		}
		got, gotFound := s.table.find(name)
		got.of = nil // which program it is of
		if gotFound != wantFound || wantFound && !reflect.DeepEqual(got, want) || !exact && (found != wantFound || found && !reflect.DeepEqual(e, want)) {
			t.Errorf("%q: found %t, %+v; without pointers %t, %+v", name, gotFound, got, wantFound, want)
		}
	}
}

// Two names of members are one where strings.EqualFold says so, and fold makes no new
// string of a name that is one already.
func TestFold(t *testing.T) {
	for _, pair := range [][2]string{{"Next", "next"}, {"KELVIN", "\u212Aelvin"}, {"ſ", "S"}, {"ÄÖ", "äö"}, {"a.b", "A.B"}} {
		if !strings.EqualFold(pair[0], pair[1]) || fold(pair[0]) != fold(pair[1]) {
			t.Errorf("%q and %q: %q, %q", pair[0], pair[1], fold(pair[0]), fold(pair[1]))
		}
	}
	same := 0
	if fold("next") != "next" || fold("a") == fold("b") || testing.AllocsPerRun(10, func() { same += len(fold("main.next")) }) != 0 || same == 0 {
		t.Error("a name in small letters")
	}
}

// The queue of events holds what its documented number says when every place of it is
// taken, by events whose texts are as long as a peer and an application can make them:
// the text of an event has 256 bytes at most, whatever its source had.
func TestEventQueueMemory(t *testing.T) {
	gate := make(chan struct{})
	defer close(gate)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	s := newTest(t, WithEvents(func(Event) { <-gate }))
	h := s.host
	long := func() string { return strings.Repeat("\x00é", 1<<14) } // 48 KiB each, and none can be kept as it is
	fill := func(kind EventKind, source int) {
		h.offer(Event{Kind: kind, Remote: netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, byte(source >> 8), byte(source)}), 1), Reason: long(),
			Secure: secure.Connection{Hostname: long(), Name: long(), CommonName: long(), SerialNumber: long()}}, nil)
	}
	fill(ConnectionAccepted, 0) // the function has this one, and does not return
	for class, kind := range map[int]EventKind{classChange: ChangeDone, classRefused: ConnectionRefused, classRequest: RequestRefused, classSecurity: ConnectionAccepted} {
		for i := range eventRoom[class] + 10 {
			fill(kind, 1+i/sourceRoom) // no source has more than its share
		}
	}
	places := 0
	for class, room := range eventRoom {
		// The ten of the class of connections are of a ninth source, which has places of
		// those that have most: ten events of theirs are counted and not dropped.
		if dropped := h.events.Dropped(class); dropped != 10 && class != classSecurity || class == classSecurity && (dropped != 0 || s.Stats().SourceEventsUnlisted != 10) {
			t.Errorf("class %d: %d dropped, want the 10 that had no place", class, dropped)
		}
		places += room
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	// Measured: 1,968,216 bytes for the server and the 1152 events: 304 bytes for each place,
	// five texts of 256 bytes at most in each event, and for an event of the class of
	// connections the event beside its place.
	const limit = 2 << 20
	if held := int64(after.HeapAlloc) - int64(before.HeapAlloc); places != 1152 || h.line.Len() != eventRoom[classSecurity] || held > limit {
		t.Errorf("%d places hold %d bytes, want at most %d", places, held, limit)
	}
	runtime.KeepAlive(s)
}

// The index of the names of symbols keeps a measured number of bytes for each piece of a
// name, whatever the shape of the names: one behind the other in a long name, or many
// side by side. That is the number in the table of limits.
func TestNameIndexMemory(t *testing.T) {
	const pieces = 30_000
	deep := "a" + strings.Repeat(".a", pieces-1) // one name of the most pieces that fit 65535 bytes
	wide := make([]string, pieces/2)             // names of two pieces each, with the first in common
	for i := range wide {
		wide[i] = fmt.Sprintf("main.v%05d", i)
	}
	held := func(build func(n *names)) (bytes float64) {
		var before, after runtime.MemStats
		n := new(names)
		runtime.GC()
		runtime.ReadMemStats(&before)
		build(n)
		runtime.GC()
		runtime.ReadMemStats(&after)
		runtime.KeepAlive(n)
		return float64(int64(after.HeapAlloc) - int64(before.HeapAlloc))
	}
	// Measured on 64 bits: 47 bytes for a piece with one piece behind it, where it was 279
	// with a map in each; 103 for one of many behind the same piece; 63 for both together.
	for shape, x := range map[string]struct{ per, most float64 }{
		"one name of 30,000 pieces":     {held(func(n *names) { n.add(deep, 1) }) / pieces, 64},
		"15,000 names behind one piece": {held(func(n *names) { add(n, wide) }) / (pieces/2 + 1), 128},
		"both, and the long one twice":  {held(func(n *names) { n.add(deep, 1); n.add(deep+"[0]", 2); add(n, wide) }) / (pieces + 1 + pieces/2 + 1), 128},
	} {
		if x.per > x.most || x.per < 16 {
			t.Errorf("%s: %.0f bytes for each piece, want at most %.0f", shape, x.per, x.most)
		}
	}
	// Names that part at every piece, with so many pieces behind each. A piece with none
	// behind it takes 48 bytes, and most pieces of such names have none: so what is
	// measured is also what the pieces behind one take beyond that, for each of them.
	// Measured, for a piece: 88, 85, 80 and 76 bytes with 2, 3, 4 and 8 behind each, in a
	// list, where a map of 2 and of 3 made 176 and 133; 107 with 9 and 111 with 16, in a map;
	// 115 at most, for every number from 2 to 69.
	for fan := 2; fan < 70; fan++ {
		var all []string
		count := 0
		var grow func(name string, depth int)
		grow = func(name string, depth int) {
			if depth == 0 {
				all = append(all, name)
				return
			}
			for i := range fan {
				count++
				grow(name+"."+string(rune('a'+i)), depth-1)
			}
		}
		depth := 1
		for n := fan; n*fan <= 40_000; n *= fan {
			depth++
		}
		grow("", depth)
		bytes := held(func(n *names) { add(n, all) })
		inner := count - len(all) + 1 // the pieces that have pieces behind them, with the first
		per, beyond := bytes/float64(count), (bytes-48*float64(count))/float64(inner)/float64(fan)
		if per > 128 || per < 16 || beyond > 80 {
			t.Errorf("%d behind each piece: %.1f bytes for each of %d pieces, and %.1f beyond its own; want at most 128 and 80", fan, per, count, beyond)
		}
	}
}

func add(n *names, all []string) {
	for i, name := range all {
		n.add(name, i)
	}
}

// The entry of a symbol or a type is made when there is room for it: a client that asks for
// less, or a server without memory, costs nothing but the answer that says so.
func TestEntryIsMadeWhenThereIsRoom(t *testing.T) {
	s, err := New(ams.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	comment := strings.Repeat("c", 60_000)
	big := adscodec.DataType{Name: "ST", Size: 40}
	for i := range 20 {
		big.Members = append(big.Members, adscodec.DataType{Name: fmt.Sprint("m", i), Type: "INT", Size: 2, Offset: uint32(2 * i), Comment: comment})
	}
	if err := errors.Join(s.AddTypes(big), s.AddSymbol(Symbol{Name: "Main.x", Type: "ST", Comment: comment})); err != nil {
		t.Fatal(err)
	}
	c := newConn(&link{h: s.host, frame: s.cfg.limits.FrameData, ctx: t.Context()}, s, ams.Addr{})
	for group, name := range map[uint32]string{adscodec.GroupTypeByName: "ST", adscodec.GroupInfoByNameEx: "Main.x"} {
		ask := func(room uint32) (adscodec.ReturnCode, []byte, int) {
			var f outFrame
			took := measure.Sum(func() any {
				o, _ := c.readWriteOwn(adscodec.ReadWriteRequest{Group: group, ReadLength: room, Data: []byte(name)})
				f = c.dataFrame(ams.Header{}, o.size, room, o.add)
				return nil
			})
			c.h.memory.Add(-f.reserved)
			code, rest, err := adscodec.SplitResult(f.b[ams.HeaderLen:])
			if err != nil {
				t.Fatal(err)
			}
			return code, rest, took.Allocated
		}
		code, answer, _ := ask(1 << 24)
		if code != adscodec.CodeOK || len(answer) < len(comment) {
			t.Fatalf("%#x: %v with %d bytes", group, code, len(answer))
		}
		size := len(answer) - 4
		if code, _, _ := ask(uint32(size)); code != adscodec.CodeOK {
			t.Errorf("%#x, with room for just that: %v", group, code)
		}
		if code, _, allocated := ask(uint32(size - 1)); code != adscodec.CodeInvalidSize || allocated > 10_000 {
			t.Errorf("%#x, with too little room: %v, and %d bytes allocated", group, code, allocated)
		}
		full := int64(s.cfg.limits.Memory) - s.memory.Load()
		s.memory.Add(full)
		if code, _, allocated := ask(uint32(size)); code != adscodec.CodeNoMemory || allocated > 10_000 {
			t.Errorf("%#x, without memory: %v, and %d bytes allocated", group, code, allocated)
		}
		s.memory.Add(-full)
	}
}
