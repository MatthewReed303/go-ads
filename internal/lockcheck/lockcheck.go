// SPDX-License-Identifier: MIT

// Package lockcheck reads the source of a package for the tests that keep the rule of
// its mutexes: a Lock has the deferred Unlock of the same mutex as the next statement,
// so no panic that is recovered further up leaves a mutex held; and nothing that is not of
// this module is called while one is held.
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

// Sites is what Read found in a package.
type Sites struct {
	Locks    int      // statements that lock a mutex, with Lock or RLock
	Bare     []string // where those are that have no deferred unlock behind them
	Recovers int      // calls of recover

	// Under has the calls with a mutex held of what can be of somebody else and wait, panic
	// or call back: a method of a connection, a listener or a dialer, a function that the
	// application gave, or one of ours that ends in those. Each is "function: call". It sees
	// the function that locks, and those whose name ends with Locked, and not what they call.
	Under []string
}

// others are the names of such methods and functions.
var others = map[string]bool{
	"Accept": true, "Close": true, "CloseContext": true, "Dial": true, "DialContext": true, "LocalAddr": true, "RemoteAddr": true,
	"Read": true, "Write": true, "SetDeadline": true, "SetReadDeadline": true, "SetWriteDeadline": true,
	"PeerNetID": true, "MaxData": true, "WriteControl": true, "Next": true, "Body": true, // of a transport
	"authorizer": true, "events": true, "Events": true, "dial": true, "open": true, "fn": true, "login": true, "Login": true, "Panicked": true, "Refusing": true, "Allowed": true,
	"close": true, "hangUp": true, "lose": true, "shut": true, "end": true, "failed": true, // of ours
}

// under returns the calls of others in a function while it holds a mutex, which held says
// of its begin. A function in it is looked at by itself, as it can run at another time.
func under(name string, body *ast.BlockStmt, held bool) (calls []string) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			calls = append(calls, under(name, n.Body, false)...)
			return false
		case *ast.ExprStmt:
			held = held || unlockFor(n) != ""
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && held && others[sel.Sel.Name] {
				calls = append(calls, name+": "+types.ExprString(sel))
			}
		}
		return true
	})
	return calls
}

// Read reads the Go files of the package in dir, without its tests.
func Read(dir string) (Sites, error) {
	var r Sites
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
		for _, d := range parsed.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				r.Under = append(r.Under, under(fn.Name.Name, fn.Body, strings.HasSuffix(fn.Name.Name, "Locked"))...)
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
