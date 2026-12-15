// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Save each fresh operand before committing a batch or initialized append.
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
			if as.Def || len(as.Init()) != 0 || v.Op() != ir.OAPPEND || v.IsDDD || len(v.Args) < 2 ||
				v.Args[0] != as.X || len(v.Init()) != 0 {
				return nil
			}
			// A single zero allocation or factory already has a direct
			// path. Initialized new and composite literals need their
			// own binding so lowerInitializedNew can check the stores.
			if len(v.Args) == 2 && v.Args[1].Op() != ir.OADDR && v.Args[1].Op() != ir.OPTRLIT {
				return nil
			}
			var batch pointerBatch
			var out ir.Nodes
			for i, x := range v.Args[1:] {
				v.Args[i+1] = batch.save(fn, x, &out)
			}
			batch.commit(&out)
			if len(out) != 0 {
				return append(out, stmt)
			}
		}
		return nil
	})
}

type pointerBatch struct {
	literalSnapshots
	delayed ir.Nodes
	ordered bool
}

func (batch *pointerBatch) commit(out *ir.Nodes) {
	batch.emit(out)
	out.Append(batch.delayed...)
}

// An address-of literal does not read a plain variable until after
// sibling calls have run. A later factory may therefore be evaluated
// before a snapshot containing only loads. Do not move a factory past
// another call, an initializer or an operation that could panic.
func plainLoads(v ir.Node) bool {
	return !ir.Any(v, func(n ir.Node) bool {
		switch n.Op() {
		case ir.ONAME, ir.OLITERAL, ir.OSTRUCTLIT, ir.OARRAYLIT, ir.OSTRUCTKEY, ir.OKEY, ir.ODOT:
			return len(n.Init()) != 0
		}
		return true
	})
}

// Keep a named operand in place. A movable name is private and its
// address cannot escape. It stays live until the append commits.
func (batch *pointerBatch) save(fn *ir.Func, v ir.Node, out *ir.Nodes) ir.Node {
	if v.Op() == ir.ONAME {
		return v
	}
	switch v.Op() {
	case ir.OPTRLIT:
		lit := literalInitializer(v)
		if lit == nil {
			return v
		}
		batch.ordered = batch.ordered || !plainLoads(lit)
		return batch.owner(fn, v, lit, &batch.delayed)
	case ir.ONEW, ir.OCALLFUNC:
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
	if batch.ordered && v.Op() != ir.ONEW {
		reject(v, "cannot preserve evaluation order of mixed pointer initializers")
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
	var batch pointerBatch
	for _, k := range order {
		args[k] = batch.save(fn, args[k], &out)
	}
	batch.commit(&out)
	app := ir.NewCallExpr(pos, ir.OAPPEND, nil, args)
	return append(out, typecheck.Stmt(ir.NewAssignStmt(pos, s, app)))
}
