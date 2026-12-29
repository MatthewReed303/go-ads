// SPDX-License-Identifier: MIT

package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/internal/pipe"
)

// source parses the files of the package that are no tests, and calls visit for each
// function with a body: a declared one, by its name, or a literal in one, by that name.
func source(t *testing.T, visit func(fset *token.FileSet, name string, body *ast.BlockStmt, results *ast.FieldList)) {
	t.Helper()
	fset := token.NewFileSet()
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f.Name(), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				seen++
				visit(fset, fn.Name.Name, fn.Body, fn.Type.Results)
			}
		}
	}
	if seen < 500 {
		t.Fatalf("%d functions read: not the source of the package", seen)
	}
}

func selector(e ast.Expr) (of, name string) {
	if s, ok := e.(*ast.SelectorExpr); ok {
		if x, ok := s.X.(*ast.Ident); ok {
			of = x.Name
		}
		return of, s.Sel.Name
	}
	return "", ""
}

// Every goroutine of the server starts in goLocked, and every function that a timer
// calls is one of guarded: both end in host.caught when the server panics there, so no
// panic of the server ends the process. The one goroutine beside them is that of fault,
// which closes the server after such a panic and recovers by itself.
func TestGoroutinesStartInOnePlace(t *testing.T) {
	starts, timers := map[string]int{}, 0
	source(t, func(fset *token.FileSet, name string, body *ast.BlockStmt, _ *ast.FieldList) {
		ast.Inspect(body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.GoStmt:
				starts[name]++
				if name != "goLocked" && name != "fault" {
					t.Errorf("%s: a go statement in %s, and not in goLocked", fset.Position(n.Pos()), name)
				}
			case *ast.CallExpr:
				if of, fn := selector(n.Fun); fn == "AfterFunc" && (of == "time" || of == "context") {
					timers++
					call, _ := n.Args[1].(*ast.CallExpr)
					if call == nil {
						t.Errorf("%s: the function of a timer is not one of guarded", fset.Position(n.Pos()))
					} else if _, made := selector(call.Fun); made != "guarded" {
						t.Errorf("%s: the function of a timer is made by %s, not by guarded", fset.Position(n.Pos()), made)
					}
				}
			}
			return true
		})
	})
	if starts["goLocked"] != 1 || starts["fault"] != 1 || timers < 3 {
		t.Errorf("go statements %v and %d timers: the test does not see what it is about", starts, timers)
	}
}

// Memory is reserved in one place, a lease, and who has a lease defers free of it in the
// function that got it: what nobody took over with pass is given back however the
// function ends, a panic included. A function that returns the lease leaves that to its
// caller, which is held to the same.
func TestReservationsAreGivenBackByDefer(t *testing.T) {
	// The functions that return a lease, by their result.
	gives := map[string]bool{}
	source(t, func(_ *token.FileSet, name string, _ *ast.BlockStmt, results *ast.FieldList) {
		if results == nil {
			return
		}
		for _, r := range results.List {
			if id, ok := r.Type.(*ast.Ident); ok && id.Name == "lease" {
				gives[name] = true
			}
		}
	})
	if !gives["held"] || !gives["wholeFrame"] {
		t.Fatalf("the functions that return a lease: %v", gives)
	}
	leases := 0
	source(t, func(fset *token.FileSet, name string, body *ast.BlockStmt, _ *ast.FieldList) {
		got, freed := map[string]token.Pos{}, map[string]bool{}
		ast.Inspect(body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				_, fn := selector(n.Fun)
				if fn == "reserve" && name != "held" && name != "more" {
					t.Errorf("%s: %s reserves memory without a lease", fset.Position(n.Pos()), name)
				}
			case *ast.AssignStmt:
				call, _ := n.Rhs[0].(*ast.CallExpr)
				if call == nil || len(n.Rhs) != 1 {
					break
				}
				if _, fn := selector(call.Fun); gives[fn] {
					at := 0 // held returns the lease first, wholeFrame second
					if fn == "wholeFrame" {
						at = 1
					}
					if id, ok := n.Lhs[at].(*ast.Ident); ok && id.Name != "_" {
						got[id.Name] = n.Pos()
					} else {
						t.Errorf("%s: the lease of %s has no name", fset.Position(n.Pos()), fn)
					}
				}
			case *ast.DeferStmt:
				if of, fn := selector(n.Call.Fun); fn == "free" {
					freed[of] = true
				}
			}
			return true
		})
		for lease, pos := range got {
			if leases++; !freed[lease] && !gives[name] {
				t.Errorf("%s: %s has the lease %s and does not defer its free", fset.Position(pos), name, lease)
			}
		}
	})
	if leases < 10 {
		t.Errorf("%d leases found: the test does not see what it is about", leases)
	}
}

// What the application gets about a request is made in one place, and so is an event of a
// connection that is answered: nobody can leave out who asks. The other places with the
// number of a connection are before it is one.
func TestWhoAsksIsToldFromOnePlace(t *testing.T) {
	made := map[string][]string{}
	source(t, func(fset *token.FileSet, name string, body *ast.BlockStmt, _ *ast.FieldList) {
		ast.Inspect(body, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			typ, _ := lit.Type.(*ast.Ident)
			if typ == nil || typ.Name != "Request" && typ.Name != "Event" {
				return true
			}
			numbered := typ.Name == "Request"
			for _, e := range lit.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					key, _ := kv.Key.(*ast.Ident)
					numbered = numbered || key != nil && key.Name == "ConnID"
				}
			}
			if numbered && !slices.Contains(made[typ.Name], name) {
				made[typ.Name] = append(made[typ.Name], name)
			}
			return true
		})
	})
	slices.Sort(made["Event"])
	if want := []string{"accept", "eventOf", "learn", "shake"}; !slices.Equal(made["Request"], []string{"requestOf"}) || !slices.Equal(made["Event"], want) {
		t.Errorf("requests are made in %v, and events of a connection in %v, want %v", made["Request"], made["Event"], want)
	}
}

// A panic on a goroutine that is of no connection ends the server; so does one whose
// connection cannot be ended, as ending it panics too. A connection ends for its own.
func TestPanicEndsWhatItIsOf(t *testing.T) {
	for what, of := range map[string]func(s *Server) ends{
		"of the server": func(*Server) ends { return nil },
		"of what cannot be ended": func(*Server) ends {
			return endsWith(func() { panic("the end fails") })
		},
	} {
		s := newTest(t)
		func() {
			defer s.caught(of(s), new(bool))
			panic("a fault of the test")
		}()
		select {
		case <-s.Done():
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: the server did not end", what)
		}
		if st := s.Stats(); st.Panics != 1 || st.Faults != 1 {
			t.Errorf("%s: %+v", what, st)
		}
	}
	s := newTest(t, InsecureAllowAnyClient())
	client, conn := pipe.Conns("192.0.2.20:5000", "192.0.2.10:48898")
	defer func() { _ = client.Close() }()
	s.accept(conn, false)
	var c *link
	for c == nil {
		time.Sleep(time.Millisecond)
		s.mu.Lock()
		for l := range s.links {
			c = l
		}
		s.mu.Unlock()
	}
	func() {
		defer s.caught(c, new(bool))
		panic("a fault of the test")
	}()
	for s.Stats().Connections > 0 {
		time.Sleep(time.Millisecond)
	}
	select {
	case <-s.Done():
		t.Error("of a connection: the server ended")
	default:
	}
	if st := s.Stats(); st.Panics != 1 || st.Faults != 0 {
		t.Errorf("of a connection: %+v", st)
	}
}

// What the queue calls with no event waiting does nothing.
func TestPlaceWithoutEvent(t *testing.T) {
	calls := 0
	s := newTest(t, WithEvents(func(Event) { calls++ }))
	if s.deliver(Event{}); calls != 0 {
		t.Error("the function was called")
	}
}

// The pieces of the index that a table does not ask for in its ordinary work.
func TestNamePiecesApart(t *testing.T) {
	n := new(names)
	if n.drop("a"); n.behind("a") != nil {
		t.Error("a piece behind nothing")
	}
	s := newTest(t)
	if err := s.AddSymbol(Symbol{Name: "Main.v", Type: "INT"}); err != nil {
		t.Fatal(err)
	}
	whole, _ := s.table.find("Main.v")
	if e, rel := s.table.walk(whole, ""); rel != inside || e.Name != whole.Name {
		t.Errorf("the symbol itself: %v, %v", e.Name, rel)
	}
	// An array type that says more elements than it has bytes has none.
	broken := adscodec.DataType{Name: "A", Type: "INT", Size: 2, Dimensions: []adscodec.Dimension{{Lower: 0, Length: 4}}}
	if _, ok := element(broken, "1"); ok {
		t.Error("an element of an array that is smaller than its number of elements")
	}
}
