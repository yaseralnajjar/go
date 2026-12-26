// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A local header can start as a borrow and receive fresh storage later.
// Give such a binding one private owner for its lexical lifetime. As for
// named results, evaluate each replacement before exchanging headers.
// The caller's input is never itself a destination of an exchange.
func bindTextUpdates(fn *ir.Func, fresh func(*ir.Func) bool) {
	var names ir.NameSet
	var compound map[*ir.AssignOpStmt]*ir.Name
	var scope lexicalScope
	scope.walk(fn.Body, func(n ir.Node, _ *lexicalScope) {
		if len(n.Init()) != 0 {
			return
		}
		switch as := n.(type) {
		case *ir.AssignStmt:
			if x := privateText(fn, as.X); x != nil && !as.Def && as.Y != nil && (producesText(as.Y, fresh) || producesText(x, fresh)) {
				names.Add(x)
			}
		case *ir.AssignOpStmt:
			if x := privateText(fn, as.X); x != nil && as.AsOp == ir.OADD && types.Identical(x.Type(), as.Y.Type()) {
				names.Add(x)
				if compound == nil {
					compound = make(map[*ir.AssignOpStmt]*ir.Name)
				}
				compound[as] = x
			}
		}
	})
	if len(names) == 0 {
		return
	}

	// A private name has no address computation or side effects.
	// Lower += before planning so it goes through the same exchange.
	if len(compound) != 0 {
		rewriteStatements(fn, func(n ir.Node) ir.Nodes {
			as, _ := n.(*ir.AssignOpStmt)
			x := compound[as]
			if x == nil {
				return nil
			}
			add := ir.NewAddStringExpr(as.Pos(), ir.Nodes{x, as.Y})
			add.SetType(x.Type())
			add.SetTypecheck(1)
			return ir.Nodes{typecheck.Stmt(ir.NewAssignStmt(as.Pos(), x, add))}
		})
	}
	// Reuse the same declaration, assignment and exit rules as named
	// results. A parameter gets a new slot. A local keeps its identity.
	b := textBindings{
		fn: fn, fresh: fresh, names: names, joined: names,
		current: make(map[*ir.Name]*ir.Name),
		initial: make(map[*ir.Name]*ir.AssignStmt),
	}
	if !b.plan(nil) {
		return
	}
	b.planTextTransfers()
	for x := range b.initial {
		b.current[x] = x
	}
	var entry ir.Nodes
	for _, field := range fn.Type().RecvParams() {
		x, _ := field.Nname.(*ir.Name)
		if !names.Has(x) {
			continue
		}
		as := ir.NewAssignStmt(x.Pos(), nil, copyString(x))
		b.current[x] = bindOwnerSlot(fn, as, x.Type())
		entry.Append(typecheck.Stmt(as))
	}
	b.apply(entry)
}

func privateText(fn *ir.Func, v ir.Node) *ir.Name {
	x, ok := v.(*ir.Name)
	if !ok || x.Curfn != fn || x.Class != ir.PAUTO && x.Class != ir.PPARAM || ir.IsBlank(x) ||
		!x.Type().IsString() || x.Addrtaken() || x.IsClosureVar() || x.AutoTemp() || x.Esc() == ir.EscHeap {
		return nil
	}
	return x
}

func (b *textBindings) localDeclaration(x *ir.Name, as *ir.AssignStmt) bool {
	if x.Class != ir.PAUTO || !recordDecl(as, x) {
		return false
	}
	if as.Y == nil {
		return !as.Def && x.Defn == nil
	}
	return as.Def && x.Defn == as && (as.Y.Op() == ir.ONAME || as.Y.Op() == ir.OLITERAL || independentText(as.Y, b.fresh))
}

// A tuple produces several values. Only a checked data result can
// supply an owner. The lowered error pair is always static.
func producesText(v ir.Node, fresh func(*ir.Func) bool) bool {
	if x, ok := v.(*ir.Name); ok {
		if as, ok := x.Defn.(*ir.AssignListStmt); ok {
			fresh(directTarget(resultInvocation(as.Rhs)))
			return slices.Contains(tupleTextOwners(as), x)
		}
		if as, ok := x.Defn.(*ir.AssignStmt); ok && as.Def && as.X == x && as.Y != nil {
			return independentText(as.Y, fresh)
		}
		return false
	}
	return independentText(v, fresh)
}

func independentText(v ir.Node, fresh func(*ir.Func) bool) bool {
	switch v.Op() {
	case ir.OADDSTR, ir.OBYTES2STR, ir.ORUNES2STR:
		return true
	}
	target := directTarget(v)
	return target != nil && fresh(target)
}

// The same backwards walk answers two questions. A live view needs a
// snapshot across a change of owner. A fresh source can exchange its
// storage with the destination only if no path reads that generation
// again. The snapshot audit checks the rewritten graph independently.
func (b *textBindings) planTextTransfers() {
	fn, names := b.fn, b.names
	views := make(map[*ir.Name]*ir.Name)
	var donors ir.NameSet
	moves := make(map[ir.Node]bool)
	// Follow a projection to its original storage even when the
	// intermediate header is dead at the next write or transfer.
	track := func(x, src *ir.Name) {
		if x == nil || src == nil || names.Has(x) {
			return
		}
		if root := views[src]; root != nil {
			src = root
		}
		views[x] = src
	}
	var scope lexicalScope
	scope.walk(fn.Body, func(n ir.Node, _ *lexicalScope) {
		if tuple, ok := n.(*ir.AssignListStmt); ok {
			if call := splitSource(tuple); call != nil {
				for i, field := range stringViewFields(directTarget(call)) {
					if field.Type.IsString() {
						track(privateText(fn, tuple.Lhs[i]), borrowedStringArg(call))
					}
				}
			}
			return
		}
		as, ok := n.(*ir.AssignStmt)
		if !ok || as.Y == nil || len(as.Y.Init()) != 0 || !as.Y.Type().IsString() {
			return
		}
		x := privateText(fn, as.X)
		if x == nil {
			return
		}
		if !as.Def {
			src := privateText(fn, as.Y)
			if names.Has(x) && src != nil && !names.Has(src) && src.Class == ir.PAUTO &&
				types.IdenticalStrict(x.Type(), src.Type()) && producesText(src, b.fresh) && !ir.Reassigned(src) {
				donors.Add(src)
				moves[as] = true
			}
			return
		}
		if names.Has(x) || x.Class != ir.PAUTO || x.Defn != as || !recordDecl(as, x) {
			return
		}
		track(x, stringSource(as.Y))
	})
	for x, root := range views {
		if !names.Has(root) && !donors.Has(root) {
			delete(views, x)
		}
	}
	if len(views) == 0 && len(donors) == 0 {
		return
	}
	g := newForwardGraph()
	for x := range views {
		g.uses[x] = nil
	}
	for x := range donors {
		g.uses[x] = nil
	}
	g.list(fn.Body, new(flowPoint), flowTargets{})
	if !g.valid {
		return
	}
	for x := range donors {
		// A second visit through a loop also counts as a read unless
		// the declaration (including a tuple binding) runs again.
		g.liveGeneration(x, func(n ir.Node) bool { return n == x.Defn }, func(n ir.Node) bool {
			if moves[n] && n.(*ir.AssignStmt).Y == x {
				delete(moves, n)
			}
			return true
		})
	}
	b.moves = moves
	var keep ir.NameSet
	for x, root := range views {
		g.liveGeneration(x, func(n ir.Node) bool { return n == x.Defn }, func(n ir.Node) bool {
			// A transfer is optional. Leave storage with its original
			// owner when any view still needs it after the assignment.
			if moves[n] && n.(*ir.AssignStmt).Y == root {
				delete(moves, n)
			}
			if names.Has(root) && overwritesHeader(n, nil, root) {
				keep.Add(x)
				return false
			}
			return true
		})
	}
	if len(keep) == 0 {
		return
	}
	rewriteStatements(fn, func(n ir.Node) ir.Nodes {
		if tuple, ok := n.(*ir.AssignListStmt); ok {
			return snapshotTuple(fn, tuple, keep)
		}
		as, ok := n.(*ir.AssignStmt)
		if !ok || !as.Def {
			return nil
		}
		x, _ := as.X.(*ir.Name)
		if !keep.Has(x) || x.Defn != as {
			return nil
		}
		var before ir.Nodes
		if as.Y.Op() != ir.ONAME {
			before = stageSlots(fn, []*ir.Node{&as.Y}, nil)
		}
		as.Y = copyString(as.Y)
		return append(before, as)
	})
}

// Preserve just the projections that survive a change of owner. Keep
// the call in place and bind each copy after all results are available.
func snapshotTuple(fn *ir.Func, as *ir.AssignListStmt, keep ir.NameSet) ir.Nodes {
	if splitSource(as) == nil {
		return nil
	}
	body := ir.Nodes{as}
	for i, v := range as.Lhs {
		x, _ := v.(*ir.Name)
		if !keep.Has(x) || x.Defn != as {
			continue
		}
		for _, init := range as.Init() {
			d, ok := init.(*ir.Decl)
			if !ok || d.X != x {
				continue
			}
			tmp := fn.NewLocal(x.Pos(), typecheck.LookupNum(".ownershipSlot", len(fn.Dcl)), x.Type())
			d.X, tmp.Defn, as.Lhs[i] = tmp, as, tmp
			save := ir.NewAssignStmt(as.Pos(), x, copyString(tmp))
			save.Def, x.Defn = true, save
			save.PtrInit().Append(ir.NewDecl(x.Pos(), ir.ODCL, x))
			body.Append(typecheck.Stmt(save))
			break
		}
	}
	if len(body) == 1 {
		return nil
	}
	return body
}
