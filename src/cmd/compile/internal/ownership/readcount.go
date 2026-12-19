// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// readCounts records a parameter index i for local functions that
// establish 0 <= result[0] <= len(arg[i]) on every normal return.
type readCounts map[*ir.Func]int

func (reads readCounts) record(fn *ir.Func, buf *ir.Name) {
	for i, param := range fn.Type().Params() {
		if param.Nname == buf {
			reads[fn] = i
			return
		}
	}
}

func (reads readCounts) buffer(fn *ir.Func, results ir.Nodes) *ir.Name {
	call := errorTuple(results)
	if call == nil {
		return nil
	}
	i, ok := reads[directTarget(call)]
	if !ok || i >= len(call.Args) {
		return nil
	}
	buf, ok := call.Args[i].(*ir.Name)
	if !ok || buf.Curfn != fn || buf.IsClosureVar() || ir.Reassigned(buf) {
		return nil
	}
	return buf
}

// Inspect the original error tuples, before splitting error results
// into text and tag. An unchanged argument and result carry the bound
// through a chain of direct wrappers, including io.ReadFull.
func (reads readCounts) guards(funcs []*ir.Func) map[*ir.BinaryExpr]*ir.Name {
	if len(reads) == 0 {
		return nil
	}
	ir.VisitFuncsBottomUp(funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			if fn.Type().Recv() != nil || len(fn.Body) != 1 {
				continue
			}
			ret, ok := fn.Body[0].(*ir.ReturnStmt)
			if !ok || len(ret.Init()) != 0 {
				continue
			}
			if buf := reads.buffer(fn, ret.Results); buf != nil && buf.Class == ir.PPARAM {
				reads.record(fn, buf)
			}
		}
	})
	guards := make(map[*ir.BinaryExpr]*ir.Name)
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
						reads.guard(guards, fn, prev, s.Cond)
					case *ir.ReturnStmt:
						if len(s.Init()) == 0 && len(s.Results) == 1 {
							reads.guard(guards, fn, prev, s.Results[0])
						}
					}
					prev = stmt
				}
			})
		})
	}
	return guards
}

// Record facts on comparisons, not on the count variable. A second
// read can overwrite n immediately after the test. The lower bound on
// the unchanged header still holds on the corresponding control edge.
func (reads readCounts) guard(guards map[*ir.BinaryExpr]*ir.Name, fn *ir.Func, prev, cond ir.Node) {
	as, ok := prev.(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2 || len(as.Lhs) != 2 {
		return
	}
	n, ok := as.Lhs[0].(*ir.Name)
	if !ok || n.Class != ir.PAUTO || n.Curfn != fn || n.Addrtaken() || n.IsClosureVar() {
		return
	}
	buf := reads.buffer(fn, as.Rhs)
	if buf == nil || ir.Any(cond, func(v ir.Node) bool { return writesIndex(v, n, nil) }) {
		return
	}
	ir.Visit(cond, func(v ir.Node) {
		if cmp, ok := v.(*ir.BinaryExpr); ok {
			if x, _, k := limitOperands(cmp); x == n && k >= 0 {
				guards[cmp] = buf
			}
		}
	})
}
