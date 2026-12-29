// SPDX-License-Identifier: MIT

package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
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
