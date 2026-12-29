// SPDX-License-Identifier: MIT

package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"strings"
	"testing"
)

// Every Lock of this package has the deferred Unlock of the same mutex as the next
// statement, so no panic leaves a mutex held: see guard.
func TestLocksAreReleasedByDefer(t *testing.T) {
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset, found, checked := token.NewFileSet(), 0, 0
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, f.Name(), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		check := func(list []ast.Stmt) {
			for i, s := range list {
				want := unlockFor(s)
				if want == "" {
					continue
				}
				checked++
				got := ""
				if i+1 < len(list) {
					if d, ok := list[i+1].(*ast.DeferStmt); ok {
						got = types.ExprString(d.Call)
					}
				}
				if got != want {
					t.Errorf("%s: no \"defer %s\" behind the Lock", fset.Position(s.Pos()), want)
				}
			}
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BlockStmt:
				check(n.List)
			case *ast.CaseClause:
				check(n.Body)
			case *ast.CommClause:
				check(n.Body)
			case *ast.ExprStmt:
				if unlockFor(n) != "" {
					found++
				}
			}
			return true
		})
	}
	// All of them were looked at, and the test still reads the source.
	if found != checked || found < 100 {
		t.Errorf("%d locks, %d of them checked", found, checked)
	}
}

// unlockFor returns the call that has to follow a statement, when that is a Lock.
func unlockFor(s ast.Stmt) string {
	e, ok := s.(*ast.ExprStmt)
	if !ok {
		return ""
	}
	call, ok := e.X.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return ""
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Lock" && sel.Sel.Name != "RLock" {
		return ""
	}
	return types.ExprString(sel.X) + "." + strings.Replace(sel.Sel.Name, "Lock", "Unlock", 1) + "()"
}
