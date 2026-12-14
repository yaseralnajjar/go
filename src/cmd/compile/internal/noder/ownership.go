// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"strconv"

	"cmd/compile/internal/syntax"
	"cmd/compile/internal/types2"
)

// Check imports and direct spawns before constant folding can erase a
// reference. The ownership pass checks the typed call later.
func (pw *pkgWriter) checkOwnershipSyntax(noders []*noder) {
	allowed := make(map[*syntax.CallStmt]bool)
	for _, p := range noders {
		syntax.Inspect(p.file, func(n syntax.Node) bool {
			switch n := n.(type) {
			case *syntax.ImportDecl:
				// A blank import can accompany unused linkname declarations.
				// It cannot supply an identifier, including to generic bodies.
				if path, err := strconv.Unquote(n.Path.Value); err == nil && path == "unsafe" && (n.LocalPkgName == nil || n.LocalPkgName.Value != "_") {
					pw.errorf(n, "ownership: import of %q is unsupported", path)
				}
			case *syntax.FuncDecl:
				if pw.curpkg.Path() == "main" && n.Recv == nil && n.Name.Value == "main" && n.Body != nil {
					for _, stmt := range n.Body.List {
						if loop, ok := stmt.(*syntax.ForStmt); ok && len(loop.Body.List) == 1 {
							if _, ok := loop.Init.(*syntax.RangeClause); ok {
								stmt = loop.Body.List[0]
							}
						}
						if call, ok := stmt.(*syntax.CallStmt); ok && call.Tok == syntax.Go {
							allowed[call] = true
						}
					}
				}
			case *syntax.CallStmt:
				if n.Tok == syntax.Go && !allowed[n] {
					pw.errorf(n, "ownership: goroutines are unsupported outside direct worker spawns in main")
				}
			}
			return true
		})
	}
}

// A generic body may first be instantiated in a different package. Retain
// the local callees it references even when there is no local IR for the
// caller. The ownership pass follows the rest of the call graph.
func (pw *pkgWriter) keepOwnershipHelpers(roots map[string]bool) {
	for fn, decl := range pw.funDecls {
		sig := fn.Signature()
		if decl.Body == nil || sig.TypeParams().Len()+sig.RecvTypeParams().Len() == 0 {
			continue
		}
		syntax.Inspect(decl.Body, func(n syntax.Node) bool {
			if name, ok := n.(*syntax.Name); ok {
				switch obj := pw.info.Uses[name].(type) {
				case *types2.Func:
					if obj.Pkg() == pw.curpkg {
						key := obj.Name()
						if obj.Signature().Recv() != nil {
							key = "." + key
						}
						roots[key] = true
					}
				case *types2.Var:
					if obj.Parent() == pw.curpkg.Scope() {
						roots[obj.Name()] = true
					}
				}
			}
			return true
		})
	}
}
