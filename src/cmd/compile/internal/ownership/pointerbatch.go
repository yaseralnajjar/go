// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Save each fresh operand before committing a multi-element append.
// If a later factory panics the ordinary local drop path still owns
// every earlier result. Keep the original append intact so growth uses
// the same capacity as Go's single allocation for the whole batch.
func lowerPointerBatches(fn *ir.Func) {
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || as.Y == nil || as.X.Op() != ir.ONAME || !pointerSlice(as.X.Type()) {
			return nil
		}
		switch v := as.Y.(type) {
		case *ir.CompLitExpr:
			return pointerSliceLiteral(fn, as, v)
		case *ir.CallExpr:
			if as.Def || len(as.Init()) != 0 || v.Op() != ir.OAPPEND || v.IsDDD || len(v.Args) < 3 ||
				v.Args[0] != as.X || len(v.Init()) != 0 {
				return nil
			}
			var out ir.Nodes
			for i, x := range v.Args[1:] {
				if x.Op() != ir.ONAME {
					v.Args[i+1] = savePointerOperand(fn, x, &out)
				}
			}
			if len(out) != 0 {
				return append(out, stmt)
			}
		}
		return nil
	})
}

// Keep a named operand in place. A movable name is private and its
// address cannot escape. It stays live until the append commits.
func savePointerOperand(fn *ir.Func, v ir.Node, out *ir.Nodes) ir.Node {
	if v.Op() == ir.ONAME {
		return v
	}
	switch v.Op() {
	case ir.ONEW, ir.OPTRLIT, ir.OCALLFUNC:
		if len(v.Init()) != 0 {
			return v
		}
	case ir.OADDR:
		if newInitializer(fn, v) == nil {
			return v
		}
	default:
		return v
	}
	save := ir.NewAssignStmt(v.Pos(), nil, v)
	name := bindOwnerSlot(fn, save, v.Type())
	*out = append(*out, typecheck.Stmt(save))
	return name
}

// A dense literal has one owner per slot and exact capacity. Save
// values in source order, then transfer them in index order. Check the
// length against the explicit entries before allocating compiler memory.
func pointerSliceLiteral(fn *ir.Func, as *ir.AssignStmt, lit *ir.CompLitExpr) ir.Nodes {
	s := as.X.(*ir.Name)
	if !as.Def || s.Defn != as || s.Class != ir.PAUTO || s.Curfn != fn || s.Addrtaken() || s.IsClosureVar() ||
		!recordDecl(as, s) || lit.Op() != ir.OSLICELIT || len(lit.Init()) != 0 || lit.Prealloc != nil ||
		!types.Identical(s.Type(), lit.Type()) || lit.Len != int64(len(lit.List)) ||
		lit.Len > ir.MaxImplicitStackVarSize/s.Type().Elem().Size() {
		return nil
	}
	pos := lit.Pos()
	args := make(ir.Nodes, len(lit.List)+1)
	args[0] = s
	order := make([]int, len(lit.List))
	var i int64
	for j, v := range lit.List {
		if pair, ok := v.(*ir.KeyExpr); ok {
			if len(pair.Init()) != 0 || len(pair.Key.Init()) != 0 || pair.Key.Op() != ir.OLITERAL {
				return nil
			}
			i = bound(pair.Key, -1)
			v = pair.Value
		}
		if i < 0 || i >= lit.Len || args[i+1] != nil || !types.Identical(v.Type(), s.Type().Elem()) {
			return nil
		}
		i++
		args[i] = v
		order[j] = int(i)
	}
	mk := ir.NewMakeExpr(pos, ir.OMAKESLICE, ir.NewInt(pos, 0), ir.NewInt(pos, lit.Len))
	mk.SetType(lit.Type())
	mk.SetTypecheck(1)
	as.Y = mk
	out := ir.Nodes{as}
	if lit.Len == 0 {
		return out
	}
	for _, k := range order {
		args[k] = savePointerOperand(fn, args[k], &out)
	}
	app := ir.NewCallExpr(pos, ir.OAPPEND, nil, args)
	return append(out, typecheck.Stmt(ir.NewAssignStmt(pos, s, app)))
}
