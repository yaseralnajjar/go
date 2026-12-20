// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
)

// A snapshot's declaration is its only acquisition point. Each point
// therefore has a single incoming stack of obligations, even in a loop.
// A saved result stays live through deferred calls but skips its drop.
type snapshotState struct {
	top    *ir.Name
	moved  *ir.Name
	result *ir.Name
}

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
				if src == nil && as.Y.Op() != ir.OADDSTR && as.Y.Op() != ir.OBYTES2STR && !ownsString(directTarget(as.Y)) {
					return nil, "unknown acquisition"
				}
			case *ir.AssignListStmt:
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
func verifySnapshots(fn *ir.Func, defs snapshotDefs, returns bool) string {
	g := newForwardGraph()
	f := g.forward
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
	lists := backingRoots(fn, roots)
	for x := range lists {
		g.uses[x] = nil
	}
	exit := new(flowPoint)
	entry := g.list(fn.Body, exit, flowTargets{})
	if !g.valid {
		return "unknown control flow"
	}
	if !g.boundViews(entry, roots, lists) {
		return "snapshot view may be read before initialization"
	}
	// No reference to the checker's declaration order is needed. Recover
	// it from the order in which the generated program acquires storage.
	parent := make(map[*ir.Name]*ir.Name)
	return verifyObligations(f, entry, "outstanding snapshot at exit", func(p *flowPoint, s *snapshotState) string {
		for _, use := range p.uses {
			wants := lists[use.root]
			if wants == nil {
				wants = []*ir.Name{roots[use.root]}
			}
			for _, want := range wants {
				for x := s.top; x != want; x = parent[x] {
					if x == nil {
						return "use outside lifetime"
					}
				}
			}
		}
		if overwritesHeader(f.stmt[p], roots, s.result) {
			return "overwritten snapshot or result"
		}
		switch n := f.stmt[p].(type) {
		case *ir.AssignStmt:
			x, _ := n.X.(*ir.Name)
			if defs[x] != nil {
				if defs[x] != n || p.def != x {
					return "unexpected assignment"
				}
				if roots[x] == x {
					if _, seen := parent[x]; seen || s.moved != nil {
						return "duplicate acquisition"
					}
					parent[x] = s.top
					s.top = x
				}
			} else if src, ok := n.Y.(*ir.Name); ok && roots[src] != nil {
				if !returns || s.result != nil || x == nil || !x.AutoTemp() && x.Class != ir.PPARAMOUT ||
					stringOwner(fn, src) != roots[src] {
					return "invalid transfer"
				}
				s.moved, s.result = roots[src], x
			}
		case *ir.CallExpr:
			if borrowRuntimeCall(n) == "ownershipFreeString" {
				x := releasedString(n)
				if s.moved != nil && s.top == s.moved {
					s.top = parent[s.top]
				}
				if x == nil || x != s.top || x == s.moved {
					return "wrong release"
				}
				s.top = parent[x]
			}
		case *ir.ReturnStmt:
			if returns {
				if len(n.Results) != 1 {
					return "missing result"
				}
				v := n.Results[0]
				if s.result != nil {
					if v != s.result {
						return "wrong result"
					}
				} else if !ir.IsConst(v, constant.String) || ir.StringVal(v) != "" {
					return "unverified result"
				}
			}
			if s.moved != nil && s.top == s.moved {
				s.top = parent[s.top]
			}
			s.result, s.moved = nil, nil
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
