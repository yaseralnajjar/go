// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// The final assignment is also the completion. An early return
// could skip it and a deferred call could outlive it. Check both
// before substitution and when recovering the lifted worker's effects.
func invalidResultControl(n ir.Node) bool {
	switch n.Op() {
	case ir.ORETURN, ir.ODEFER, ir.OGO, ir.OGOTO, ir.OCLOSURE:
		return true
	}
	return false
}

// A task may finish by writing a scalar in the parent, or its own
// element of a private array or slice. Deliver the value with the
// completion instead. No task holds a pointer to its parent's storage.
//
// Require an immediate Wait. No observer can distinguish the original
// store from the write at receipt. Indexed results can arrive in any
// order because distinct iterations own distinct elements.
func (g *taskGroup) result(main, task *ir.Func, site int, loop *ir.RangeStmt, count int64, outside ir.Nodes) bool {
	if g.launched != count || g.pending != 0 || len(task.Body) == 0 {
		return false
	}
	as, ok := task.Body[len(task.Body)-1].(*ir.AssignStmt)
	if !ok || as.Y == nil || as.Def || len(as.Init()) != 0 || !scalar(as.X.Type()) {
		return false
	}

	target := as.X
	var key *ir.Name
	repeated := loop != nil
	if repeated {
		idx, ok := target.(*ir.IndexExpr)
		if !ok || idx.Op() != ir.OINDEX || len(idx.Init()) != 0 || idx.RType != nil || !loop.Def || !loop.DistinctVars {
			return false
		}
		key, ok = idx.Index.(*ir.Name)
		if !ok || !key.IsClosureVar() || key.Outer != loop.Key || key.Canonical() != loop.Key || key.Type() != types.Types[types.TINT] || key.Addrtaken() || writesIndices(task.Body, key, nil) {
			return false
		}
		target = idx.X
	}
	v, ok := target.(*ir.Name)
	if !ok || !v.IsClosureVar() || v.Outer == nil || v.Outer != v.Canonical() || v.Addrtaken() {
		return false
	}
	dst := v.Outer
	if !privateOutput(main, task, site, dst, count, outside) {
		return false
	}

	// The assignment is the only use. A return or another deferred
	// call would require a separate proof of the last visible write.
	uses := 0
	if ir.Any(task, func(n ir.Node) bool {
		if n == v {
			uses++
		}
		return invalidResultControl(n)
	}) || uses != 1 {
		return false
	}
	task.ClosureVars = slices.DeleteFunc(task.ClosureVars, func(x *ir.Name) bool { return x == v })
	g.output = dst
	pos := as.Pos()
	t := as.X.Type()
	task.Body = task.Body[:len(task.Body)-1]
	value := as.Y
	// For a range with at most one iteration the only possible key
	// is zero. Send just the value and rebuild the index at receipt.
	indexed := repeated && count > 1
	if indexed && compactTaskResult(t) {
		// The low half carries the exact value bits. Narrow before
		// widening so a negative integer cannot overwrite the index.
		index := typecheck.Conv(key, types.Types[types.TUINT64])
		high := ir.NewBinaryExpr(pos, ir.OLSH, index, ir.NewInt(pos, 32))
		low := typecheck.Conv(PackScalar(value), types.Types[types.TUINT32])
		value = typecheck.Expr(ir.NewBinaryExpr(pos, ir.OOR, high, typecheck.Conv(low, index.Type())))
	} else if indexed {
		// Use the normal move and drop rules for a two-word message.
		// The receiver releases it before advancing to the next result.
		row := types.NewStruct([]*types.Field{
			types.NewField(pos, typecheck.Lookup("index"), key.Type()),
			types.NewField(pos, typecheck.Lookup("value"), t),
		})
		p, bind := taskMessage(task, pos, typecheck.Expr(ir.NewUnaryExpr(pos, ir.ONEW, ir.TypeNode(row))))
		task.Body = append(task.Body, bind,
			typecheck.Stmt(ir.NewAssignStmt(pos, typecheck.DotField(pos, p, 0), key)),
			typecheck.Stmt(ir.NewAssignStmt(pos, typecheck.DotField(pos, p, 1), value)))
		value = p
	}
	g.done.SetType(types.NewChan(value.Type(), types.Cboth))
	ch := ir.NewClosureVar(pos, task, g.done)
	task.Body = append(task.Body, typecheck.Stmt(ir.NewSendStmt(pos, ch, value)))
	return true
}

// Observing a length or a scalar element cannot leave an alias behind.
// A launch may range over its own output. Each iteration reads the
// original element before its task starts. No other task writes it.
func exposesOutput(stmt ir.Node, task *ir.Func, dst *ir.Name, launching bool, outside ir.Nodes) bool {
	var parentWork map[ir.Node]bool
	if launching && len(outside) != 0 {
		parentWork = make(map[ir.Node]bool, len(outside))
		for _, stmt := range outside {
			parentWork[stmt] = true
		}
	}
	var visit func(ir.Node, ir.Node, bool) bool
	visit = func(n, parent ir.Node, exclusive bool) bool {
		if parent == stmt && parentWork[n] {
			// A later iteration can still observe a retained alias.
			// Direct scalar access is safe before launch or after Wait.
			exclusive = true
		}
		switch n := n.(type) {
		case *ir.ClosureExpr:
			if n.Func != task && capturesLocal(n.Func, dst) {
				return true
			}
		case *ir.IndexExpr:
			if n.X == dst && parent != nil && parent.Op() == ir.OADDR {
				return true
			}
		case *ir.Name:
			if n != dst || exclusive && scalar(dst.Type()) {
				return false
			}
			switch p := parent.(type) {
			case *ir.RangeStmt:
				return p.X != dst
			case *ir.IndexExpr:
				// An explicit argument is evaluated on every launch. An
				// earlier task could already be writing that element.
				return launching && !exclusive || p.Op() != ir.OINDEX || p.X != dst || !scalar(p.Type())
			case *ir.UnaryExpr:
				return p.Op() != ir.OLEN && p.Op() != ir.OCAP
			}
			return true
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, n, exclusive) })
	}
	return visit(stmt, nil, false)
}

// Check storage and isolation through the launch. The matching Wait
// immediately follows, so later uses cannot overlap the task.
func privateOutput(main, task *ir.Func, site int, dst *ir.Name, count int64, outside ir.Nodes) bool {
	if dst.Curfn != main || dst.Class != ir.PAUTO || dst.AutoTemp() || dst.IsClosureVar() || dst.Addrtaken() {
		return false
	}
	declared := false
	for i, stmt := range main.Body[:site+1] {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || as.X != dst {
			if exposesOutput(stmt, task, dst, i == site, outside) {
				return false
			}
			continue
		}
		if declared || len(as.Init()) != 1 {
			return false
		}
		d, ok := as.Init()[0].(*ir.Decl)
		if !ok || d.X != dst {
			return false
		}
		switch t := dst.Type(); {
		case scalar(t):
			if count != 1 || as.Y != nil && as.Y.Op() != ir.OLITERAL {
				return false
			}
		case t.IsArray():
			if as.Y != nil && as.Y.Op() != ir.OARRAYLIT || t.NumElem() < count {
				return false
			}
		case t.IsSlice():
			if taskSliceLength(as.Y) < count {
				return false
			}
		default:
			return false
		}
		declared = true
	}
	return declared
}

// The index and a small integer or Boolean fit in one channel word.
func compactTaskResult(t *types.Type) bool {
	return wordScalar(t) && t.Size() <= 4
}

func taskMessage(fn *ir.Func, pos src.XPos, value ir.Node) (*ir.Name, ir.Node) {
	p := fn.NewLocal(pos, typecheck.LookupNum(".taskResult", len(fn.Dcl)), value.Type())
	as := ir.NewAssignStmt(pos, p, value)
	as.Def, p.Defn = true, as
	as.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, p))
	return p, typecheck.Stmt(as)
}

func (g *taskGroup) receive(pos src.XPos, checks *taskChecks, count int64) ir.Nodes {
	recv := ir.NewUnaryExpr(pos, ir.ORECV, g.done)
	if g.output == nil {
		return ir.Nodes{typecheck.Stmt(recv)}
	}
	if scalar(g.output.Type()) {
		return ir.Nodes{typecheck.Stmt(ir.NewAssignStmt(pos, g.output, recv))}
	}
	p, bind := taskMessage(g.output.Curfn, pos, typecheck.Expr(recv))
	var index, value ir.Node
	if t := g.output.Type().Elem(); count == 1 {
		index, value = ir.NewInt(pos, 0), p
	} else if compactTaskResult(t) {
		index = typecheck.Expr(ir.NewBinaryExpr(pos, ir.ORSH, p, ir.NewInt(pos, 32)))
		value = UnpackScalar(typecheck.Conv(p, types.Types[types.TUINT32]), t)
	} else {
		index = typecheck.DotField(pos, p, 0)
		value = typecheck.DotField(pos, p, 1)
	}
	dst := ir.NewIndexExpr(pos, g.output, index)
	store := ir.NewAssignStmt(pos, dst, value)
	checks.stores = append(checks.stores, store)
	return ir.Nodes{bind, typecheck.Stmt(store)}
}

// The launch proof bounds every index written to a result message.
// Check it again at the receiving end before trusting the delivered
// word. As with interface dispatch, install the private runtime trap
// only after checking the ordinary source operations.
func (c *taskChecks) guard(fn *ir.Func) {
	for _, store := range c.stores {
		dst, ok := store.X.(*ir.IndexExpr)
		if !ok || len(store.Init()) != 0 || !ir.Any(fn, func(n ir.Node) bool { return n == store }) {
			reject(store, "cannot verify WaitGroup result delivery")
			continue
		}
		pos := store.Pos()
		trap := typecheck.Call(pos, typecheck.LookupRuntime("ownershipFatal"), nil, false)
		store.PtrInit().Append(typecheck.Stmt(ir.NewIfStmt(pos, guardCondition(dst), ir.Nodes{trap}, nil)))
	}
}
