// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"go/constant"
)

func validListAcquisition(fn *ir.Func, x *ir.Name, as *ir.AssignStmt) bool {
	if as == nil || !listBinding(as, as.Y) || x != as.X || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() || x.AutoTemp() {
		return false
	}
	call, ok := as.Y.(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || call.IsDDD || call.GoDefer || len(call.Init()) != 0 || !types.Identical(call.Type(), x.Type()) {
		return false
	}
	if borrowRuntimeCall(call) == "ownershipMakeSlice" {
		return len(call.Args) == 3 && call.Args[0] == call.Args[1] && len(call.Args[0].Init()) == 0 &&
			(call.Args[0].Op() == ir.ONAME || bound(call.Args[0], -1) >= 0) && bound(call.Args[2], -1) == x.Type().Elem().Size()
	}
	return listCall(call) != nil && len(call.Args) == directTarget(call).Type().NumParams() && (call.Args[0].Op() == ir.ONAME || ir.IsConst(call.Args[0], constant.String))
}

// Rebuild obligations from the final IR, including views of returned
// arrays. The only transfer is a saved return value with its base and
// capacity intact. A join must agree on both the drop stack and result.
func verifyListResults(fn *ir.Func, defs map[*ir.Name]*ir.AssignStmt) string {
	g := newForwardGraph()
	f := g.forward
	roots := make(map[*ir.Name]*ir.Name)
	for x, as := range defs {
		if !validListAcquisition(fn, x, as) {
			return "invalid list acquisition"
		}
		roots[x] = x
		g.uses[x] = nil
	}
	for _, x := range fn.Dcl {
		if x.Class != ir.PAUTO || !stringList(x.Type()) || x.AutoTemp() {
			continue
		}
		src := x
		for steps := 0; src != nil && roots[src] == nil; steps++ {
			if steps > len(fn.Dcl) {
				return "cycle in list views"
			}
			as, ok := src.Defn.(*ir.AssignStmt)
			if !ok || !listBinding(as, as.Y) {
				break
			}
			src = listSource(as.Y)
		}
		if root := roots[src]; root != nil {
			roots[x] = root
			g.uses[x] = nil
		}
	}
	entry := g.list(fn.Body, new(flowPoint), flowTargets{})
	if !g.valid {
		return "unverified list control flow"
	}
	if !g.boundViews(entry, roots, nil) {
		return "list view may be read before initialization"
	}
	parent := make(map[*ir.Name]*ir.Name)
	type state struct{ top, moved, result *ir.Name }
	return verifyObligations(f, entry, "outstanding list at exit", func(p *flowPoint, s *state) string {
		for _, use := range p.uses {
			for x := s.top; x != roots[use.root]; x = parent[x] {
				if x == nil {
					return "list used outside lifetime"
				}
			}
		}
		if overwritesHeader(f.stmt[p], roots, s.result) {
			return "overwritten list or result"
		}
		switch n := f.stmt[p].(type) {
		case *ir.AssignStmt:
			dst, _ := n.X.(*ir.Name)
			if defs[dst] != nil {
				if _, seen := parent[dst]; seen || defs[dst] != n || p.def != dst || s.moved != nil {
					return "invalid list definition"
				}
				parent[dst] = s.top
				s.top = dst
			} else if dst != nil && stringList(dst.Type()) && (dst.AutoTemp() || dst.Class == ir.PPARAMOUT) && returnsList(fn) {
				if s.result != nil || n.Y == nil {
					return "invalid saved list result"
				}
				s.result = dst
				if plainNil(n.Y) {
					break
				}
				src := listPrefix(n.Y)
				if defs[src] == nil {
					return "invalid list transfer"
				}
				if view, ok := n.Y.(*ir.SliceExpr); ok && !view.Bounded() {
					return "unbounded list transfer"
				}
				if call := listCall(defs[src].Y); call != nil && call.Args[0] != listInput(fn) {
					return "list returned with a different source"
				}
				s.moved = src
			}
		case *ir.CallExpr:
			switch borrowRuntimeCall(n) {
			case "ownershipStoreString":
				if len(n.Args) != 3 || len(n.Init()) != 0 {
					return "invalid string store"
				}
				x, _ := n.Args[0].(*ir.Name)
				v := n.Args[2]
				source := listInput(fn)
				if defs[x] == nil || borrowRuntimeCall(defs[x].Y) != "ownershipMakeSlice" || source == nil || v != source && (v.Op() != ir.OSLICESTR || stringSource(v) != source) {
					return "invalid stored string source"
				}
			case "ownershipFreeList":
				if s.moved != nil && s.top == s.moved {
					s.top = parent[s.top]
				}
				if s.top == nil || len(n.Args) != 1 || n.Args[0] != s.top || len(n.Init()) != 0 {
					return "incorrect list release"
				}
				s.top = parent[s.top]
			}
		case *ir.ReturnStmt:
			if returnsList(fn) && (len(n.Results) != 1 || s.result != nil && n.Results[0] != s.result || s.result == nil && !plainNil(n.Results[0])) {
				return "unverified list result"
			}
			if s.moved != nil && s.top == s.moved {
				s.top = parent[s.top]
			}
			s.moved, s.result = nil, nil
		}
		return ""
	})
}
