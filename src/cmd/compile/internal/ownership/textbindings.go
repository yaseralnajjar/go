// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// bindTextResults turns successive writes to private named string results
// into local declarations. The input to a parallel store always refers to
// the preceding version. A bare return reads the current versions, with
// the zero value on paths returning before the first assignment.
//
// A top-level store dominates every subsequent read in the absence of a
// jump. A conditional write needs a merge, and a captured slot needs its
// original identity. Leave both to the ordinary result checks.
func bindTextResults(fn *ir.Func, text textResults) {
	var names ir.NameSet
	for i, f := range text {
		if !text.owns(i) || f.Sym == nil || f.Sym.IsBlank() {
			continue
		}
		x, ok := f.Nname.(*ir.Name)
		if !ok || x.Class != ir.PPARAMOUT || x.Curfn != fn || x.Addrtaken() || x.Esc() == ir.EscHeap {
			return
		}
		names.Add(x)
	}
	if len(names) == 0 {
		return
	}

	// Check every write before changing the body. In particular, hidden
	// assignments in initializers do not dominate the enclosing statement.
	var top ir.Node
	var invalid func(ir.Node) bool
	invalid = func(n ir.Node) bool {
		switch n.Op() {
		case ir.OGOTO, ir.OCLOSURE, ir.ODEFER:
			return true
		}
		count, tracked := 0, 0
		directWrites(n, func(x *ir.Name) {
			count++
			if names.Has(x) {
				tracked++
			}
		})
		if tracked != 0 {
			if top != n || len(n.Init()) != 0 {
				return true
			}
			switch as := n.(type) {
			case *ir.AssignStmt:
				if as.Def || as.Y == nil {
					return true
				}
			case *ir.AssignListStmt:
				if as.Op() != ir.OAS2 || as.Def || tracked != len(as.Lhs) || count != tracked || resultInvocation(as.Rhs) == nil {
					return true
				}
			default:
				return true
			}
		}
		return ir.DoChildrenWithHidden(n, invalid)
	}
	for _, top = range fn.Body {
		if invalid(top) {
			return
		}
	}

	current := make(map[*ir.Name]*ir.Name)
	var read func(ir.Node) ir.Node
	read = func(n ir.Node) ir.Node {
		if x, ok := n.(*ir.Name); ok && names.Has(x) {
			if value := current[x]; value != nil {
				return value
			}
			return ir.NewZero(x.Pos(), x.Type())
		}
		if r, ok := n.(*ir.ReturnStmt); ok && len(r.Results) == 0 {
			for _, f := range fn.Type().Results() {
				if f.Sym == nil || f.Sym.IsBlank() {
					r.Results.Append(ir.NewZero(n.Pos(), f.Type))
				} else {
					r.Results.Append(f.Nname.(*ir.Name))
				}
			}
		}
		ir.EditChildrenWithHidden(n, read)
		return n
	}
	for i, n := range fn.Body {
		switch as := n.(type) {
		case *ir.AssignStmt:
			if x, ok := as.X.(*ir.Name); ok && names.Has(x) {
				as.Y = read(as.Y)
				current[x] = bindOwnerSlot(fn, as, x.Type())
				fn.Body[i] = typecheck.Stmt(as)
				continue
			}
		case *ir.AssignListStmt:
			if x, ok := as.Lhs[0].(*ir.Name); ok && names.Has(x) {
				for j, v := range as.Rhs {
					as.Rhs[j] = read(v)
				}
				for j, dst := range as.Lhs {
					x := dst.(*ir.Name)
					current[x] = declareOwnerSlot(fn, as, x.Type())
					as.Lhs[j] = current[x]
				}
				as.Def = true
				fn.Body[i] = typecheck.Stmt(as)
				continue
			}
		}
		fn.Body[i] = read(n)
	}
}
