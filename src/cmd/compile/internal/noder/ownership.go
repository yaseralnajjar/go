// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import "cmd/compile/internal/syntax"

// Check the single-spawn restriction before constant folding can erase
// a second go statement. The ownership pass checks the typed call later.
func (pw *pkgWriter) checkOwnershipSpawns(noders []*noder) {
	var allowed *syntax.CallStmt
	for _, p := range noders {
		syntax.Inspect(p.file, func(n syntax.Node) bool {
			switch n := n.(type) {
			case *syntax.FuncDecl:
				if pw.curpkg.Path() == "main" && n.Recv == nil && n.Name.Value == "main" && n.Body != nil {
					for _, stmt := range n.Body.List {
						if call, ok := stmt.(*syntax.CallStmt); ok && call.Tok == syntax.Go {
							allowed = call
							break
						}
					}
				}
			case *syntax.CallStmt:
				if n.Tok == syntax.Go && n != allowed {
					pw.errorf(n, "ownership: goroutines are unsupported outside a single direct worker spawn in main")
				}
			}
			return true
		})
	}
}
