// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// origins resolves each header to the acquisition that keeps its bytes
// alive. Cache every step of a chain, even when the declaration table
// starts with the last alias. A nil entry marks the path in progress:
// encountering it again would make the view its own source.
func (defs snapshotDefs) origins() (map[*ir.Name]*ir.Name, string) {
	roots := make(map[*ir.Name]*ir.Name, len(defs))
	var path []*ir.Name
	for x, def := range defs {
		if x.Defn != def {
			return nil, "inconsistent snapshot declaration"
		}
		path = path[:0]
		root := x
		for {
			if known, ok := roots[root]; ok {
				if known == nil {
					return nil, "cycle in snapshot views"
				}
				root = known
				break
			}
			roots[root] = nil
			path = append(path, root)
			var src *ir.Name
			switch as := defs[root].(type) {
			case *ir.AssignStmt:
				if as.X != root || !as.Def || as.Y == nil {
					return nil, "invalid declaration"
				}
				src = stringSource(as.Y)
				if src == nil && as.Y.Op() != ir.OADDSTR && as.Y.Op() != ir.OBYTES2STR && as.Y.Op() != ir.ORUNES2STR && !ownsString(directTarget(as.Y)) {
					return nil, "unknown acquisition"
				}
			case *ir.AssignListStmt:
				if tupleTextOwner(as) == root {
					break
				}
				call := splitSource(as)
				if call == nil || !slices.Contains(as.Lhs, ir.Node(root)) {
					return nil, "invalid string view assignment"
				}
				src = borrowedStringArg(call)
				if src == nil {
					return nil, "missing string view source"
				}
			default:
				return nil, "invalid snapshot origin"
			}
			if src == nil {
				break
			}
			root = src
		}
		for _, name := range path {
			roots[name] = root
		}
	}
	return roots, ""
}

// verifySnapshots reads the lowered control flow, independently of the
// checker's heap list. Require the same obligations on every incoming
// edge. A loop must restore its entry state before the next iteration.
func verifySnapshots(fn *ir.Func, defs snapshotDefs, early map[ir.Node]*ir.Name, returns bool) string {
	g := newForwardGraph()
	f := g.forward
	f.rangeInputs = make(map[*flowPoint]*flowPoint)
	// Views share storage for reads. A transfer still requires a chain
	// of full header copies, checked by stringOwner at the store.
	roots, problem := defs.origins()
	if problem != "" {
		return problem
	}
	for x := range roots {
		g.uses[x] = nil
	}
	// Rebuild the backing set from the declarations after lowering.
	lists := backingRoots(fn, roots, nil)
	for x := range lists {
		g.uses[x] = nil
	}
	exit := new(flowPoint)
	entry := g.list(fn.Body, exit, flowTargets{})
	if !g.valid {
		return "unknown control flow"
	}
	if !g.boundViews(entry, roots, lists) {
		return "snapshot view may be uninitialized or cross a change of owner"
	}
	// No reference to the checker's declaration order is needed. Recover
	// it from the order in which the generated program acquires storage.
	order := make(dropOrder)
	return verifyObligationsFunc(f, entry, "outstanding snapshot at exit", dropState.equal, func(p *flowPoint, s *dropState) string {
		for _, use := range p.uses {
			// The graph records every parallel destination as an
			// access. The verified owner slot is being initialized
			// here, after the argument and call points have run.
			if as, ok := f.stmt[p].(*ir.AssignListStmt); ok && defs[use.root] == as && tupleTextOwner(as) == use.root {
				continue
			}
			// A list of literals or caller-owned strings has an empty
			// backing set. Only a scalar header needs its own root.
			wants, container := lists[use.root]
			if !container {
				wants = []*ir.Name{roots[use.root]}
			}
			for _, want := range wants {
				if !s.contains(order, want) {
					return "use outside lifetime"
				}
			}
		}
		if overwritesHeader(f.stmt[p], roots, s.result) {
			as, ok := f.stmt[p].(*ir.AssignListStmt)
			if !ok || !s.snapshotRotation(as, order, roots) {
				return "overwritten snapshot or result"
			}
		}
		switch n := f.stmt[p].(type) {
		case *ir.AssignStmt:
			x, _ := n.X.(*ir.Name)
			if defs[x] != nil {
				if defs[x] != n || p.def != x {
					return "unexpected assignment"
				}
				if roots[x] == x && !s.push(order, x) {
					return "duplicate acquisition"
				}
			} else if src, ok := n.Y.(*ir.Name); ok && roots[src] != nil {
				if !returns || !s.contains(order, roots[src]) || s.result != nil || x == nil || !x.AutoTemp() && x.Class != ir.PPARAMOUT ||
					stringOwner(fn, src) != roots[src] {
					return "invalid transfer"
				}
				s.moved, s.result = roots[src], x
			}
		case *ir.AssignListStmt:
			if x := tupleTextOwner(n); x != nil {
				if defs[x] != n || roots[x] != x || !s.push(order, x) {
					return "invalid tuple acquisition"
				}
			}
		case *ir.CallExpr:
			if borrowRuntimeCall(n) == "ownershipFreeString" && !s.release(order, releasedString(n), early[n]) {
				return "wrong release"
			}
		case *ir.ReturnStmt:
			if returns {
				i := 0
				if len(n.Results) != 1 {
					i = tupleStringIndex(fn.Type())
					if i < 0 || len(n.Results) != fn.Type().NumResults() {
						return "missing result"
					}
				}
				v := n.Results[i]
				if s.result != nil {
					if v != s.result {
						return "wrong result"
					}
				} else if !ir.IsConst(v, constant.String) || ir.StringVal(v) != "" {
					return "unverified result"
				}
			}
			s.finish()
		}
		return ""
	})
}

// A no-op conversion between string types preserves the allocation
// base and size. A substring or expression with an initializer need not.
func releasedString(n ir.Node) *ir.Name {
	call, ok := n.(*ir.CallExpr)
	if !ok || !plainRuntimeCall(call, "ownershipFreeString", 1) {
		return nil
	}
	v := call.Args[0]
	if conv, ok := v.(*ir.ConvExpr); ok && conv.Op() == ir.OCONVNOP && len(conv.Init()) == 0 {
		v = conv.X
	}
	x, ok := v.(*ir.Name)
	if !ok || !x.Type().IsString() || x.Class != ir.PAUTO {
		return nil
	}
	return x
}

// Reconstruct the two sets from the final IR. Each tracked operand
// must be a live owner and must receive another owner. The drop order
// belongs to the slots, so a bijection requires no change to the set
// of live obligations. A saved result is already spoken for.
func (s dropState) snapshotRotation(as *ir.AssignListStmt, order dropOrder, roots map[*ir.Name]*ir.Name) bool {
	if s.moved != nil || s.result != nil || as.Op() != ir.OAS2 || as.Def || len(as.Init()) != 0 || len(as.Lhs) < 2 || len(as.Lhs) != len(as.Rhs) {
		return false
	}
	var dst, src ir.NameSet
	for i, lhs := range as.Lhs {
		x, xok := lhs.(*ir.Name)
		y, yok := as.Rhs[i].(*ir.Name)
		if !xok || !yok || x.Class != ir.PAUTO || x.IsClosureVar() || x.Addrtaken() || dst.Has(x) || src.Has(y) ||
			x.Type() == nil || !x.Type().IsString() || !types.IdenticalStrict(x.Type(), y.Type()) {
			return false
		}
		// Every source is checked as a destination by set equality.
		if (roots[x] == nil) != (roots[y] == nil) || roots[x] != nil && (roots[x] != x || !s.contains(order, x)) {
			return false
		}
		dst.Add(x)
		src.Add(y)
	}
	for x := range dst {
		if !src.Has(x) {
			return false
		}
	}
	return true
}
