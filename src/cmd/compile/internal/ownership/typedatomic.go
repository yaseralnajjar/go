// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

func atomicType(t *types.Type) bool {
	if t == nil || !t.IsStruct() || t.Sym() == nil || t.Sym().Pkg.Path != "sync/atomic" {
		return false
	}
	switch t.Sym().Name {
	case "Bool", "Int32", "Int64", "Uint32", "Uint64", "Uintptr":
		return true
	}
	return false
}

// A typed atomic has a stable address and cannot be copied after use.
// Allow a declaration, implicit zero initialization and direct methods.
// Check before inlining turns the receiver into a field address.
func auditAtomics(pkg *ir.Package) {
	var visit func(ir.Node, ir.Node, ir.Node) bool
	visit = func(n, parent, grand ir.Node) bool {
		if atomicType(n.Type()) && n.Op() != ir.OTYPE {
			if x, ok := n.(*ir.Name); ok {
				switch p := parent.(type) {
				case *ir.Decl:
					if p.X == x {
						return false
					}
				case *ir.AssignStmt:
					if p.X == x && p.Y == nil && x.Class == ir.PAUTO {
						return false
					}
				case *ir.AddrExpr:
					if c, ok := grand.(*ir.CallExpr); ok {
						if receiver, _ := syncReceiver(c); receiver == x && c.Args[0] == p {
							return false
						}
					}
				}
			}
			reject(n, "typed atomic requires a direct method on a stable variable")
			return false
		}
		return ir.DoChildrenWithHidden(n, func(c ir.Node) bool { return visit(c, n, parent) })
	}
	for _, fn := range pkg.Funcs {
		for _, n := range fn.Body {
			visit(n, nil, nil)
		}
	}
}
