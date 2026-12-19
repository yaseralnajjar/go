// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// foldMapAliases gives a direct header copy the identity of its source.
// Both bindings must keep the same header. Go's declaration order then
// guarantees that the source is live throughout the new binding's scope.
// The original name still goes through the ordinary ownership checks, so
// aliasing cannot hide a write, extend an iteration or add another drop.
func foldMapAliases(fn *ir.Func) {
	var aliases map[*ir.Name]*ir.Name
	var oracle ir.ReassignOracle
	for _, p := range fn.Dcl {
		if p.Class != ir.PAUTO || p.IsClosureVar() || p.Addrtaken() || p.Curfn != fn || !BorrowableMapType(p.Type()) {
			continue
		}
		as, ok := p.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != p || len(as.Init()) != 1 {
			continue
		}
		decl, ok := as.Init()[0].(*ir.Decl)
		if !ok || decl.X != p || len(decl.Init()) != 0 {
			continue
		}
		q, ok := as.Y.(*ir.Name)
		if !ok || q == p || q.Class != ir.PAUTO && q.Class != ir.PPARAM || q.IsClosureVar() || q.Curfn != fn ||
			p.DictIndex != q.DictIndex || !types.IdenticalStrict(p.Type(), q.Type()) {
			continue
		}
		if aliases == nil {
			aliases = make(map[*ir.Name]*ir.Name)
			oracle.Init(fn)
		}
		if !oracle.Reassigned(p) && !oracle.Reassigned(q) {
			aliases[p] = q
		}
	}
	if len(aliases) == 0 {
		return
	}

	// A captured header needs a separate lifetime proof for the closure.
	ir.Visit(fn, func(n ir.Node) {
		if lit, ok := n.(*ir.ClosureExpr); ok {
			for _, v := range lit.Func.ClosureVars {
				delete(aliases, v.Canonical())
			}
		}
	})
	for p, q := range aliases {
		root := q
		for aliases[root] != nil {
			root = aliases[root]
		}
		for p != root {
			next := aliases[p]
			aliases[p] = root
			p = next
		}
	}
	substituteAliases(fn, aliases)
}

// Replace a checked local copy with its stable source. The declaration
// is the only write and evaluating its right side has no effects.
func substituteAliases(fn *ir.Func, aliases map[*ir.Name]*ir.Name) {
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		switch v := n.(type) {
		case *ir.AssignStmt:
			if x, ok := v.X.(*ir.Name); ok && aliases[x] != nil && x.Defn == v {
				return typecheck.Stmt(ir.NewBlockStmt(v.Pos(), nil))
			}
		case *ir.Name:
			if root := aliases[v]; root != nil {
				return root
			}
			return n
		}
		ir.EditChildren(n, edit)
		return n
	}
	ir.EditChildren(fn, edit)
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(p *ir.Name) bool { return aliases[p] != nil })
}
