// SPDX-License-Identifier: MIT

// Package lockcheck reads the source of a package for the tests that keep the rule of
// its mutexes: a Lock has the deferred Unlock of the same mutex as the next statement,
// so no panic that is recovered further up leaves a mutex held.
package lockcheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"
)

// Report is what Read found in a package.
type Report struct {
	Locks    int      // statements that lock a mutex, with Lock or RLock
	Bare     []string // where those are that have no deferred unlock behind them
	Recovers int      // calls of recover
}

// Read reads the Go files of the package in dir, without its tests.
func Read(dir string) (Report, error) {
	var r Report
	files, err := os.ReadDir(dir)
	if err != nil {
		return r, err
	}
	fset := token.NewFileSet()
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, filepath.Join(dir, f.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			return r, err
		}
		check := func(list []ast.Stmt) {
			for i, s := range list {
				want := unlockFor(s)
				if want == "" {
					continue
				}
				r.Locks++
				got := ""
				if i+1 < len(list) {
					if d, ok := list[i+1].(*ast.DeferStmt); ok {
						got = types.ExprString(d.Call)
					}
				}
				if got != want {
					r.Bare = append(r.Bare, fset.Position(s.Pos()).String()+`: no "defer `+want+`" behind the Lock`)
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
			case *ast.CallExpr:
				if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "recover" {
					r.Recovers++
				}
			}
			return true
		})
	}
	return r, nil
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
