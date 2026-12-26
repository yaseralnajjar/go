// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"go/constant"
)

// A growing list owns the array of headers, never the bytes. The array
// may move at every append, so a stored view or active iterator would
// require a distinct loan. Immediate read-only calls finish before growth.
func (c *checker) growList(as *ir.AssignStmt, x *ir.Name, direct bool) ir.Node {
	if !direct || x.Curfn != c.fn || x.Class != ir.PAUTO || x.AutoTemp() || x.IsClosureVar() || x.Addrtaken() || c.frame != nil {
		reject(as, "growing string list requires a private local header")
		return as
	}
	if listDefinition(as, x) {
		if listSource(as.Y) != nil || c.live[x] != 0 {
			reject(as, "growing string list requires fresh storage")
			return as
		}
		for _, root := range c.backingRoots[x] {
			if root.Class != ir.PPARAM && (c.strings[root] == nil || c.live[root] <= 0) {
				reject(as, "appended string must outlive its list")
				return as
			}
		}
		c.bindList(as, true)
		record := c.sliceRecord(x)
		c.heap = append(c.heap, x)
		pos := as.Pos()
		return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{as, ir.NewAssignStmt(pos, record, nil)}))
	}
	record := c.growing[x]
	if record == nil || c.live[x] <= 0 || !selfAppend(as, x) || len(as.Init()) != 0 {
		reject(as, "expected append to a private string list")
		return as
	}
	for _, loop := range c.loops {
		if loop.rangeRoot == x {
			reject(as, "cannot grow a string list during range")
			return as
		}
	}
	call := as.Y.(*ir.CallExpr)
	if call.IsDDD || len(call.Args) < 2 || len(call.Init()) != 0 {
		reject(as, "string list append needs individual elements")
		return as
	}
	for _, v := range call.Args[1:] {
		if v.Op() != ir.ONAME && !ir.IsConst(v, constant.String) {
			reject(v, "bind a string list element before use")
			return as
		}
		c.value(v)
	}
	c.extend(x, int64(len(call.Args)-1))
	recordSliceStorage(call, record)
	return as
}

// Recheck private storage and append operands in the lowered body.
// In particular a borrowed header cannot become a growth destination.
func freshList(as *ir.AssignStmt) bool {
	v := as.Y
	if v == nil || ir.IsNil(v) {
		return true
	}
	if conv, ok := v.(*ir.ConvExpr); ok {
		return conv.Op() == ir.OCONVNOP && ir.IsNil(conv.X) && len(conv.Init()) == 0 && len(conv.X.Init()) == 0
	}
	lit, ok := v.(*ir.CompLitExpr)
	return ok && lit.Op() == ir.OSLICELIT && len(lit.Init()) == 0 && lit.Len == int64(len(lit.List))
}

func validListAppend(as *ir.AssignStmt, s, record *ir.Name) bool {
	if as.Def || len(as.Init()) != 0 || !selfAppend(as, s) {
		return false
	}
	call := as.Y.(*ir.CallExpr)
	if call.IsDDD || len(call.Init()) != 0 || len(call.Args) < 2 || typecheck.Target.OwnershipAppends[call] != record {
		return false
	}
	for _, arg := range call.Args[1:] {
		if arg.Type() != s.Type().Elem() || len(arg.Init()) != 0 {
			return false
		}
		if x, ok := arg.(*ir.Name); ok {
			if x.Curfn != s.Curfn || x.IsClosureVar() || x.Class != ir.PAUTO && x.Class != ir.PPARAM {
				return false
			}
		} else if !ir.IsConst(arg, constant.String) {
			return false
		}
	}
	return true
}
