// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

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

// verifySnapshots reads the lowered control flow, independently of the
// checker's heap list. Require the same obligations on every incoming
// edge. A loop must restore its entry state before the next iteration.
func verifySnapshots(fn *ir.Func, defs map[*ir.Name]*ir.AssignStmt, returns bool) string {
	f := forwardFlow{stmt: make(map[*flowPoint]ir.Node), next: make(map[*flowPoint][]*flowPoint)}
	g := flowGraph{valid: true, uses: make(map[*ir.Name][]*flowPoint), forward: &f}
	// Resolve storage for reads, including views. Only a chain of full
	// header copies may also be used for a transfer.
	roots := make(map[*ir.Name]*ir.Name)
	for x, def := range defs {
		if def == nil || def.X != x || !def.Def || def.Y == nil {
			return "invalid declaration"
		}
		g.uses[x] = nil
		root := x
		for steps := 0; ; steps++ {
			as := defs[root]
			if as == nil || steps >= len(defs) || as.Y == nil {
				return "invalid snapshot origin"
			}
			src := stringSource(as.Y)
			if src == nil {
				if as.Y.Op() != ir.OADDSTR && as.Y.Op() != ir.OBYTES2STR && !ownsString(directTarget(as.Y)) {
					return "unknown acquisition"
				}
				break
			}
			root = src
		}
		roots[x] = root
	}
	exit := new(flowPoint)
	entry := g.list(fn.Body, exit, flowTargets{})
	if !g.valid {
		return "unknown control flow"
	}
	// No reference to the checker's declaration order is needed. Recover
	// it from the order in which the generated program acquires storage.
	parent := make(map[*ir.Name]*ir.Name)
	in := map[*flowPoint]snapshotState{entry: {}}
	work := []*flowPoint{entry}
	for len(work) != 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		s := in[p]
		for _, use := range p.uses {
			want := roots[use.root]
			for x := s.top; x != want; x = parent[x] {
				if x == nil {
					return "use outside lifetime"
				}
			}
		}
		switch n := f.stmt[p].(type) {
		case *ir.AssignStmt:
			x, _ := n.X.(*ir.Name)
			if x != nil && x == s.result {
				return "overwritten result"
			}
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
		if len(f.next[p]) == 0 && s != (snapshotState{}) {
			return "outstanding snapshot at exit"
		}
		for _, next := range f.next[p] {
			if old, seen := in[next]; seen {
				if old != s {
					return "inconsistent obligations at join"
				}
				continue
			}
			in[next] = s
			work = append(work, next)
		}
	}
	return ""
}

// A no-op conversion between string types preserves the allocation
// base and size. A substring or expression with an initializer need not.
func releasedString(n ir.Node) *ir.Name {
	call, ok := n.(*ir.CallExpr)
	if !ok || borrowRuntimeCall(n) != "ownershipFreeString" || len(call.Args) != 1 || len(call.Init()) != 0 {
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
