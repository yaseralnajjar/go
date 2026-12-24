// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

type textBindings struct {
	fn      *ir.Func
	fresh   func(*ir.Func) bool
	names   ir.NameSet // private text bindings
	joined  ir.NameSet // destinations with a stable owner
	current map[*ir.Name]*ir.Name
	initial map[*ir.Name]*ir.AssignStmt // declarations of mutable locals
	moves   map[ir.Node]bool            // exchanges at the source's last use
}

// bindTextResults turns successive writes to private string results
// into local declarations. The input to a parallel store always refers to
// the preceding version. A bare return reads the current versions, with
// the zero value on paths returning before the first assignment.
//
// A top-level store dominates subsequent reads. At a branch or loop,
// reserve a stable owner and exchange its header with the replacement
// only after the latter is complete. The displaced value then dies in
// the assignment's block. The same rotation and lifetime checks apply
// to generated exchanges and source-level parallel assignments.
func bindTextResults(fn *ir.Func, text textResults, returns []*ir.ReturnStmt, fresh func(*ir.Func) bool) {
	var names ir.NameSet
	for i, f := range text {
		if !text.owns(i) || f.Sym == nil || f.Sym.IsBlank() {
			continue
		}
		x, ok := f.Nname.(*ir.Name)
		if !ok || x.Class != ir.PPARAMOUT || x.Curfn != fn || x.Addrtaken() || x.Esc() == ir.EscHeap {
			return
		}
		names.Add(x)
	}
	// A local string returned after a branch has the same merge as a
	// named result. Reuse its declaration and lexical scope. The reader
	// leaves Defn unset for an implicit zero (as for var err error).
	var locals ir.NameSet
	for _, ret := range returns {
		for i, v := range ret.Results {
			x, ok := v.(*ir.Name)
			if text.owns(i) && ok && x.Class == ir.PAUTO && x.Curfn == fn && x.Defn == nil &&
				!x.AutoTemp() && !x.Addrtaken() && !x.IsClosureVar() && x.Esc() != ir.EscHeap {
				locals.Add(x)
			}
		}
	}
	if len(names) == 0 && len(locals) == 0 {
		return
	}

	b := textBindings{fn: fn, fresh: fresh, names: names}
	if !b.plan(locals) {
		return
	}
	b.current = make(map[*ir.Name]*ir.Name)
	// Reserve slots in signature order so acquisition and cleanup are
	// deterministic across builds. An empty snapshot owns no bytes.
	var entry ir.Nodes
	for _, f := range text {
		x, _ := f.Nname.(*ir.Name)
		if b.joined.Has(x) {
			as := ir.NewAssignStmt(x.Pos(), nil, copyString(ir.NewZero(x.Pos(), x.Type())))
			b.current[x] = bindOwnerSlot(fn, as, x.Type())
			entry.Append(typecheck.Stmt(as))
		}
	}

	b.apply(entry)
}

func (b *textBindings) apply(entry ir.Nodes) {
	for i, n := range b.fn.Body {
		b.fn.Body[i] = b.rewrite(n)
	}
	b.fn.Body = append(entry, b.fn.Body...)
}

func (b *textBindings) plan(locals ir.NameSet) bool {
	// Check every write before changing the body. In particular, hidden
	// assignments in initializers do not dominate the enclosing statement.
	var scope lexicalScope
	scopes := make(map[ir.Node]*lexicalScope)
	scope.walk(b.fn.Body, func(n ir.Node, s *lexicalScope) {
		scopes[n] = s
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			return
		}
		x, _ := as.X.(*ir.Name)
		if b.initial != nil && b.names.Has(x) && b.localDeclaration(x, as) {
			b.initial[x] = as
		} else if !as.Def && as.Y == nil && locals.Has(x) && recordDecl(as, x) {
			b.names.Add(x)
		}
	})
	if b.initial != nil {
		for x := range b.names {
			if x.Class == ir.PAUTO && b.initial[x] == nil {
				delete(b.names, x)
			}
		}
	}
	if len(b.names) == 0 {
		return false
	}
	var invalid func(ir.Node) bool
	invalid = func(n ir.Node) bool {
		switch n.Op() {
		case ir.OGOTO, ir.OCLOSURE, ir.ODEFER:
			return true
		}
		tracked := 0
		directWrites(n, func(x *ir.Name) {
			if b.names.Has(x) {
				tracked++
				if scopes[n] != &scope {
					b.joined.Add(x)
				}
			}
		})
		if tracked != 0 {
			if as, ok := n.(*ir.AssignStmt); ok {
				x, _ := as.X.(*ir.Name)
				if b.initial[x] == as {
					return ir.DoChildrenWithHidden(n, invalid)
				}
				if as.Y == nil {
					return scopes[n] == nil || !locals.Has(x) || !recordDecl(as, x)
				}
			}
			if scopes[n] == nil || len(n.Init()) != 0 {
				return true
			}
			switch as := n.(type) {
			case *ir.AssignStmt:
				if as.Def {
					return true
				}
			case *ir.AssignListStmt:
				if as.Op() != ir.OAS2 || as.Def || tracked != len(as.Lhs) || resultInvocation(as.Rhs) == nil {
					return true
				}
			default:
				return true
			}
		}
		return ir.DoChildrenWithHidden(n, invalid)
	}
	for _, top := range b.fn.Body {
		if invalid(top) {
			return false
		}
	}

	return true
}

func (b *textBindings) rewrite(n ir.Node) ir.Node {
	if x, ok := n.(*ir.Name); ok && b.names.Has(x) {
		if value := b.current[x]; value != nil {
			return value
		}
		return ir.NewZero(x.Pos(), x.Type())
	}
	if r, ok := n.(*ir.ReturnStmt); ok && b.initial == nil && len(r.Results) == 0 {
		for _, f := range b.fn.Type().Results() {
			if f.Sym == nil || f.Sym.IsBlank() {
				r.Results.Append(ir.NewZero(n.Pos(), f.Type))
			} else {
				r.Results.Append(f.Nname.(*ir.Name))
			}
		}
	}
	switch as := n.(type) {
	case *ir.AssignStmt:
		if x, ok := as.X.(*ir.Name); ok && b.names.Has(x) {
			if as.Y == nil {
				if !b.joined.Has(x) {
					return as
				}
				as.Def, x.Defn, b.current[x] = true, as, x
				as.Y = copyString(ir.NewZero(as.Pos(), x.Type()))
				return as
			}
			as.Y = b.rewrite(as.Y)
			if b.initial[x] == as {
				if as.Y.Op() == ir.ONAME || as.Y.Op() == ir.OLITERAL {
					as.Y = copyString(as.Y)
				}
				return as
			}
			if b.moves[as] {
				dst, src := b.current[x], as.Y
				return typecheck.Stmt(ir.NewAssignListStmt(as.Pos(), ir.OAS2, ir.Nodes{dst, src}, ir.Nodes{src, dst}))
			}
			if b.joined.Has(x) {
				return replaceText(b.fn, b.current[x], as, b.fresh)
			}
			b.current[x] = bindOwnerSlot(b.fn, as, x.Type())
			return typecheck.Stmt(as)
		}
	case *ir.AssignListStmt:
		if len(as.Lhs) == 0 {
			break
		}
		if x, ok := as.Lhs[0].(*ir.Name); ok && b.names.Has(x) {
			return b.tuple(as)
		}
	}
	ir.EditChildrenWithHidden(n, b.rewrite)
	return n
}

// Read every input before installing any new version. An existing owner
// participates in the exchange even if the new value happens to be empty.
func (b *textBindings) tuple(as *ir.AssignListStmt) ir.Node {
	for j, v := range as.Rhs {
		as.Rhs[j] = b.rewrite(v)
	}
	var old, next ir.Nodes
	for j, dst := range as.Lhs {
		x := dst.(*ir.Name)
		tmp := declareOwnerSlot(b.fn, as, x.Type())
		as.Lhs[j] = tmp
		if b.joined.Has(x) {
			old.Append(b.current[x])
			next.Append(tmp)
		} else {
			b.current[x] = tmp
		}
	}
	as.Def = true
	if len(old) > 0 {
		return exchangeText(ir.Nodes{typecheck.Stmt(as)}, old, next)
	}
	return typecheck.Stmt(as)
}

// A producer can install its result directly. A borrowed input needs a
// snapshot first, even when it refers to the value being displaced.
func replaceText(fn *ir.Func, dst *ir.Name, as *ir.AssignStmt, fresh func(*ir.Func) bool) ir.Node {
	var body ir.Nodes
	if !independentText(as.Y, fresh) {
		if as.Y.Op() != ir.ONAME && as.Y.Op() != ir.OLITERAL {
			body = stageSlots(fn, []*ir.Node{&as.Y}, body)
		}
		as.Y = copyString(as.Y)
	}
	tmp := bindOwnerSlot(fn, as, dst.Type())
	body.Append(typecheck.Stmt(as))
	return exchangeText(body, ir.Nodes{dst}, ir.Nodes{tmp})
}

func exchangeText(body, old, next ir.Nodes) ir.Node {
	pos := body[0].Pos()
	swap := ir.NewAssignListStmt(pos, ir.OAS2, append(old, next...), append(next, old...))
	body.Append(typecheck.Stmt(swap))
	return ir.NewBlockStmt(pos, body)
}

// A borrowed tuple may share an exit with a producer. Give each
// returned view an explicit local before inferring the common result
// contract. Copy only if the function returns independent storage.
func bindBorrowedReturns(fn *ir.Func) {
	rewriteStatements(fn, func(n ir.Node) ir.Nodes {
		ret, ok := n.(*ir.ReturnStmt)
		if !ok {
			return nil
		}
		call, _ := returnedCall(fn, ret)
		if call == nil || stringViewInput(call) == nil {
			return nil
		}
		return bindTextReturn(fn, ret).List
	})
}

// Bind a tuple before updating existing private names. New locals
// stay in their original declaration. An if initializer can move only
// when it declares no names. No alias may observe intermediate stores.
func bindMixedResults(fn *ir.Func) {
	rewriteStatements(fn, func(n ir.Node) ir.Nodes {
		stmt := n
		branch, conditional := n.(*ir.IfStmt)
		if conditional && len(branch.Init()) == 1 {
			stmt = branch.Init()[0]
		}
		as, ok := stmt.(*ir.AssignListStmt)
		if !ok || as.Op() != ir.OAS2 || conditional && as.Def || len(as.Lhs) < 2 || len(as.Lhs) != len(as.Rhs) {
			return nil
		}
		call := resultInvocation(as.Rhs)
		if call == nil {
			return nil
		}
		input := stringViewInput(call)
		var result, mixed, rebind bool
		for _, dst := range as.Lhs {
			x, ok := dst.(*ir.Name)
			if ir.IsBlank(dst) {
				mixed = true
				continue
			}
			if !ok || x.Curfn != fn || x.IsClosureVar() || x.Addrtaken() {
				return nil
			}
			switch {
			case x.Class == ir.PPARAMOUT && x.Type().IsString():
				result = true
			case x == input && (x.Class == ir.PAUTO || x.Class == ir.PPARAM):
				rebind = true
			case x.Class == ir.PAUTO && (x.Defn == as || scalar(x.Type())):
				mixed = true
			default:
				return nil
			}
		}
		if !rebind && (!result || !mixed && !conditional) {
			return nil
		}
		target := directTarget(call)
		if target == nil || call.GoDefer || len(call.Init()) != 0 || !verifiedAssignmentTemps(fn, target.Type(), resultCallInit(as.Rhs[0]), as) {
			return nil
		}
		decls, ok := assignmentDecls(fn, as)
		if !ok {
			return nil
		}
		body := ir.Nodes{as}
		*as.PtrInit() = nil
		as.Def = true
		for i, dst := range as.Lhs {
			if ir.IsBlank(dst) {
				continue
			}
			if decl := decls[dst.(*ir.Name)]; decl != nil {
				as.PtrInit().Append(decl)
				continue
			}
			temp := declareOwnerSlot(fn, as, dst.Type())
			as.Lhs[i] = temp
			body.Append(typecheck.Stmt(ir.NewAssignStmt(as.Pos(), dst, temp)))
		}
		if conditional {
			*branch.PtrInit() = nil
			body.Append(branch)
		}
		return body
	})
}
