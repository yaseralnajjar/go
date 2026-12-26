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

// foldStableAliases gives a direct copy of a map header or borrowed
// record pointer the identity of its source. Neither binding can change.
// Go declaration order keeps the source live throughout the copy's
// scope. All reads, writes and call operands remain visible on the root.
func foldStableAliases(fn *ir.Func, eligible func(*types.Type) bool) {
	foldAliasChains(fn, eligible, false)
}

// A saved interface can contain a published pointer. After dispatch
// specialization, substitute only chains ending at an immutable package
// record. A different pointer of the same type can still be an owner.
func foldStaticAliases(fn *ir.Func) {
	foldAliasChains(fn, pointer, true)
}

func foldAliasChains(fn *ir.Func, eligible func(*types.Type) bool, requireStatic bool) {
	var aliases map[*ir.Name]*ir.Name
	var oracle ir.ReassignOracle
	for _, p := range fn.Dcl {
		if p.Class != ir.PAUTO || p.IsClosureVar() || p.Addrtaken() || p.Curfn != fn || !eligible(p.Type()) {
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
		if !ok || q == p || !types.IdenticalStrict(p.Type(), q.Type()) {
			continue
		}
		published := requireStatic && staticRecord(q)
		if !published && (q.Class != ir.PAUTO && q.Class != ir.PPARAM || q.IsClosureVar() || q.Curfn != fn || p.DictIndex != q.DictIndex) {
			continue
		}
		if aliases == nil {
			aliases = make(map[*ir.Name]*ir.Name)
			oracle.Init(fn)
		}
		if !oracle.Reassigned(p) && (published || !oracle.Reassigned(q)) {
			aliases[p] = q
		}
	}
	if len(aliases) == 0 {
		return
	}

	// A captured binding needs a separate lifetime proof for the closure.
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
	if requireStatic {
		for p, root := range aliases {
			if !staticRecord(root) {
				delete(aliases, p)
			}
		}
	}
	if len(aliases) != 0 {
		substituteAliases(fn, aliases)
	}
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
