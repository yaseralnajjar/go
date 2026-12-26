// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A range partitions one output by iteration. A single task has
// exclusive access to a set of whole locals until the parent joins it.
type taskResult struct {
	indexed *ir.Name
	locals  []*ir.Name
}

// Prefer sending the final expression directly when it is the only
// output. A locked update uses the shared cell protocol and can coexist
// with such a result. Indexed results have an independent range proof.
func (g *taskGroup) deliver(task *ir.Func, checks *taskChecks, site int, loop *ir.RangeStmt, count int64, parent ir.Nodes) bool {
	var captures []*ir.Name
	if loop == nil && g.launched == 1 && g.pending == 0 && task.Type().NumParams() == 0 {
		captures = exclusiveCaptures(task)
	}
	if len(captures) <= 1 && g.result(task.ClosureParent, task, site, loop, count, parent) {
		return true
	}
	if len(captures) == 0 {
		return false
	}
	g.returnCaptures(task, checks, captures)
	return true
}

// A private value can travel to the worker by copy. Give all reads and
// writes, including projections, the same local storage there. Send the
// final values together so no receiver can observe a partial update.
// The caller has established an immediate Wait and a single launch site.
func exclusiveCaptures(task *ir.Func) []*ir.Name {
	var written ir.NameSet
	if ir.Any(task, func(n ir.Node) bool {
		if invalidResultControl(n) {
			return true
		}
		if call, ok := n.(*ir.CallExpr); ok {
			if x, _ := directSyncCall(call); x != nil && mutexType(x.Type()) {
				return true
			}
		}
		writesTarget(n, func(dst ir.Node) bool {
			if dst != nil {
				if v, ok := ir.OuterValue(dst).(*ir.Name); ok && v.IsClosureVar() {
					written.Add(v)
				}
			}
			return false
		})
		return false
	}) || len(written) == 0 {
		return nil
	}

	// Exclude aliases in the parent and the worker. The final pass over
	// all closures checks that no other capture crosses this interval.
	// No slices, pointers or synchronization primitives travel by copy.
	var captures []*ir.Name
	for _, v := range task.ClosureVars {
		if !written.Has(v) {
			continue
		}
		x := workerSource(task, v, nil, nil)
		if x == nil || !packageField(x.Type()) {
			return nil
		}
		captures = append(captures, v)
	}
	if len(captures) != len(written) {
		return nil
	}
	return captures
}

func (g *taskGroup) returnCaptures(task *ir.Func, checks *taskChecks, captures []*ir.Name) {
	pos := task.Pos()
	result := new(taskResult)
	copies := make(map[*ir.Name]*ir.Name)
	var init ir.Nodes
	if checks.snapshots == nil {
		checks.snapshots = make(map[*ir.Name]bool)
	}
	for _, v := range captures {
		checks.returned.Add(v)
		checks.returned.Add(v.Outer)
		checks.snapshots[v] = true
		local, bind := bindValue(task, pos, v)
		copies[v] = local
		init = append(init, bind)
		result.locals = append(result.locals, v.Outer)
	}
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if v, ok := n.(*ir.Name); ok {
			if local := copies[v]; local != nil {
				return local
			}
			return v
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	ir.EditChildrenWithHidden(task, edit)
	task.Body = append(init, task.Body...)

	// Use a single word when possible. Otherwise transfer one allocation
	// through the same move and cleanup paths as an explicit pointer send.
	value := copies[captures[0]]
	if !result.word() {
		var fields []*types.Field
		for i, v := range captures {
			fields = append(fields, types.NewField(pos, typecheck.LookupNum("value", i), v.Type()))
		}
		row := types.NewStruct(fields)
		p, bind := bindValue(task, pos, typecheck.Expr(ir.NewUnaryExpr(pos, ir.ONEW, ir.TypeNode(row))))
		task.Body = append(task.Body, bind)
		for i, v := range captures {
			task.Body = append(task.Body, typecheck.Stmt(ir.NewAssignStmt(pos, typecheck.DotField(pos, p, i), copies[v])))
		}
		value = p
	}
	g.output = result
	g.done.SetType(types.NewChan(value.Type(), types.Cboth))
	ch := ir.NewClosureVar(pos, task, g.done)
	task.Body = append(task.Body, typecheck.Stmt(ir.NewSendStmt(pos, ch, value)))
}

func (r *taskResult) word() bool {
	return len(r.locals) == 1 && wordValue(r.locals[0].Type())
}

func (r *taskResult) restore(pos src.XPos, recv *ir.UnaryExpr) ir.Nodes {
	if r.word() {
		return ir.Nodes{typecheck.Stmt(ir.NewAssignStmt(pos, r.locals[0], recv))}
	}
	p, bind := bindValue(r.locals[0].Curfn, pos, typecheck.Expr(recv))
	body := ir.Nodes{bind}
	for i, x := range r.locals {
		body = append(body, typecheck.Stmt(ir.NewAssignStmt(pos, x, typecheck.DotField(pos, p, i))))
	}
	return body
}

// Reconstruct the receive and its projections after lifting. The caller
// checks the channel identity, number of launches and drain count.
func (r *taskResult) validRestore(body ir.Nodes, bind *ir.AssignStmt, dst *ir.Name) bool {
	if r.word() {
		return len(body) == 1 && dst == r.locals[0] && !bind.Def && len(bind.Init()) == 0
	}
	if len(r.locals) == 0 || len(body) != 1+len(r.locals) || !bind.Def || dst.Defn != bind || len(bind.Init()) != 1 || !pointer(dst.Type()) {
		return false
	}
	d, ok := bind.Init()[0].(*ir.Decl)
	t := dst.Type().Elem()
	if !ok || d.Op() != ir.ODCL || d.X != dst || len(d.Init()) != 0 || !t.IsStruct() || t.NumFields() != len(r.locals) {
		return false
	}
	for i, x := range r.locals {
		as, ok := body[i+1].(*ir.AssignStmt)
		if !ok || as.Def || len(as.Init()) != 0 || as.X != x {
			return false
		}
		field, ok := as.Y.(*ir.SelectorExpr)
		if !ok || field.Op() != ir.ODOTPTR || field.X != dst || len(field.Init()) != 0 || field.Selection != t.Field(i) || !types.IdenticalStrict(x.Type(), t.Field(i).Type) {
			return false
		}
	}
	return true
}
