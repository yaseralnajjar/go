// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// Count proofs attach to uses of the original header. A comparison
// gives a minimum length on one edge. A checked window also proves
// that the operation cannot expose spare capacity.
type countProofs struct {
	guards  map[*ir.BinaryExpr]*ir.Name
	windows lengthWindows
}

// Inspect the original tuples before error lowering splits the tag
// from the message. Equality with zero requires a lower bound as
// well. A negative failure result is nonzero even for an empty slice.
func (c countProofs) recordGuards(funcs []*ir.Func) {
	for _, fn := range funcs {
		if ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGOTO || n.Op() == ir.OCLOSURE }) {
			continue
		}
		ir.Visit(fn, func(v ir.Node) {
			statementLists(v, func(list *ir.Nodes) {
				var prev ir.Node
				for _, stmt := range *list {
					switch s := stmt.(type) {
					case *ir.IfStmt:
						if init := s.Init(); len(init) != 0 {
							prev = init[len(init)-1]
						}
						c.guard(fn, prev, s.Cond)
					case *ir.ReturnStmt:
						if len(s.Init()) == 0 && len(s.Results) == 1 {
							c.guard(fn, prev, s.Results[0])
						}
					}
					prev = stmt
				}
			})
		})
	}
}

// Record facts on comparisons, not on the count variable. A second
// read can overwrite n immediately after the test. The lower bound on
// the unchanged header still holds on the corresponding control edge.
func (c countProofs) guard(fn *ir.Func, prev, cond ir.Node) {
	as, ok := prev.(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2 || len(as.Lhs) != 2 {
		return
	}
	n, ok := as.Lhs[0].(*ir.Name)
	if !ok || n.Class != ir.PAUTO || n.Curfn != fn || n.Addrtaken() || n.IsClosureVar() {
		return
	}
	buf, nonnegative := callCount(errorTuple(as.Rhs))
	if buf == nil || buf.Curfn != fn || buf.IsClosureVar() || ir.Reassigned(buf) || ir.Any(cond, func(v ir.Node) bool { return writesIndex(v, n, nil) }) {
		return
	}
	ir.Visit(cond, func(v ir.Node) {
		if cmp, ok := v.(*ir.BinaryExpr); ok {
			if x, op, k := limitOperands(cmp); x == n && k >= 0 {
				if !nonnegative && k == 0 && (op == ir.OEQ || op == ir.ONE) {
					return
				}
				c.guards[cmp] = buf
			}
		}
	})
}
