// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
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
	if n.remove("a.x"); n.remove("a.b[1]") || !n.next["a"].next[".b"].ends || len(n.next["a"].next[".b"].next) != 0 {
		t.Error("the longer name")
	}
	if !n.remove("a.b") || len(n.next) != 0 {
		t.Error("the shorter name")
	}
}

// A name that leads over pointers, round and round, is followed with the same work for
// each step: its name is put together once, and no step copies what the ones before made.
func TestPointerChainCostsEachStepTheSame(t *testing.T) {
	s, err := New(ams.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(
		s.AddTypes(adscodec.DataType{Name: "ST_Node", Size: 16, Members: []adscodec.DataType{{Name: "next", Type: "POINTER TO ST_Node", Size: 8}, {Name: "v", Type: "LINT", Size: 8, Offset: 8}}}),
		s.AddSymbol(Symbol{Name: "Main.n", Type: "ST_Node"}), s.SetPointer("Main.n.next", "Main.n")); err != nil {
		t.Fatal(err)
	}
	const step = ".NEXT^"
	steps := (maxMemberName - len("Main.n.v")) / len(step)
	name := "Main.n" + strings.Repeat(step, steps) + ".v"
	e, found := s.table.find(name)
	if want := "Main.n" + strings.Repeat(".next^", steps) + ".v"; !found || e.Name != want || e.Size != 8 {
		t.Fatalf("found %t: %.30q, %d bytes", found, e.Name, e.Size)
	}
	if _, found := s.table.find(name + "^"); found {
		t.Error("behind a number")
	}
	least := uint64(math.MaxUint64)
	for range 5 { // another goroutine of the tests can allocate meanwhile
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		s.table.find(name)
		runtime.ReadMemStats(&after)
		least = min(least, after.TotalAlloc-before.TotalAlloc)
	}
	// Measured: 35 bytes for each byte of the name. When each step copied the name so
	// far, it was more than 700.
	if limit := uint64(64 * len(name)); least > limit {
		t.Errorf("%d bytes allocated for a name of %d bytes with %d steps, want at most %d", least, len(name), steps, limit)
	}
}
