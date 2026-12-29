// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// structureForwardExits turns forward jumps to function-level labels
// into breaks from single-entry regions. A default-only switch gives
// each region a join without a loop back edge. Thus ordinary branch
// analysis, cleanup and the independent frame audit see the same exits.
//
// Go forbids a jump over a declaration still in scope at its target.
// At function level an unlabelled break already has a nested target,
// so introducing a surrounding switch cannot change its destination.
func structureForwardExits(fn *ir.Func) {
	type exit struct {
		start, end int
		jumps      []*ir.BranchStmt
	}
	var exits map[*types.Sym]*exit
	for i, stmt := range fn.Body {
		if label, ok := stmt.(*ir.LabelStmt); ok && len(label.Init()) == 0 {
			if exits == nil {
				exits = make(map[*types.Sym]*exit)
			}
			exits[label.Label] = &exit{start: i, end: i}
		}
	}
	if len(exits) == 0 {
		return
	}
	valid, found := true, false
	for i, stmt := range fn.Body {
		ir.Visit(stmt, func(n ir.Node) {
			br, ok := n.(*ir.BranchStmt)
			if !ok || br.Op() != ir.OGOTO {
				return
			}
			e := exits[br.Label]
			if e == nil || i >= e.end || len(br.Init()) != 0 {
				valid = false
				return
			}
			found = true
			e.start = min(e.start, i)
			e.jumps = append(e.jumps, br)
		})
	}
	if !valid || !found {
		return
	}

	// Keep each completed region indivisible. For crossing jumps
	// a -> c and b -> d (a < b < c < d), the region ending at d
	// must enclose the entire region ending at c. Each statement
	// enters and leaves this stack at most once.
	var body ir.Nodes
	var starts []int
	for i, stmt := range fn.Body {
		first := i
		if label, ok := stmt.(*ir.LabelStmt); ok {
			if e := exits[label.Label]; e != nil && len(e.jumps) != 0 {
				j := len(starts) - 1
				for starts[j] > e.start {
					j--
				}
				first = starts[j]
				pos := body[j].Pos()
				target := typecheck.LookupNum(".forward", i)
				for _, br := range e.jumps {
					br.SetOp(ir.OBREAK)
					br.Label = target
				}
				block := ir.NewCaseStmt(pos, nil, append(ir.Nodes(nil), body[j:]...))
				sw := ir.NewSwitchStmt(pos, nil, []*ir.CaseClause{block})
				sw.Label = target
				stmt = typecheck.Stmt(sw)
				body = body[:j]
				starts = starts[:j]
			}
		}
		body.Append(stmt)
		starts = append(starts, first)
	}
	fn.Body = body
}
