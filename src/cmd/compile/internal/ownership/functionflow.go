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

// Keep copies as writes until we have proved each read. In particular,
// changing f after g = f must not change the target of a call through g.
type functionSites struct {
	fn       *ir.Func
	callback *ir.Name
	points   map[*ir.CallExpr]*flowPoint
	writes   map[ir.Node]bool
	keep     ir.NameSet
	uses     []functionUse
}

type functionUse struct {
	call   *ir.CallExpr
	slot   *ir.Node
	x      *ir.Name
	target *ir.Name
	proof  *valueProof
}

func resolveLocalFunctions(fn *ir.Func) {
	if !slices.ContainsFunc(fn.Dcl, func(x *ir.Name) bool { return localFunction(x, fn) }) {
		return
	}
	s := functionSites{fn: fn, points: make(map[*ir.CallExpr]*flowPoint), writes: make(map[ir.Node]bool)}
	// A copy may use the parameter as its origin only when the same
	// callback is still in that slot at every invocation. The template
	// checker will also verify the lifetime and use of the callback.
	if i := CallbackIndex(fn); i >= 0 && i < len(fn.Dcl) {
		param := fn.Dcl[i]
		if param == fn.Type().Param(i).Nname && param.Class == ir.PPARAM && !param.Addrtaken() {
			var oracle ir.ReassignOracle
			oracle.Init(fn)
			if !oracle.Reassigned(param) {
				s.callback = param
			}
		}
	}
	for _, stmt := range fn.Body {
		s.scan(stmt)
	}
	if len(s.uses) > 0 && len(s.writes) > 0 {
		values := valueFlow{functions: &s}
		values.analyze(fn)
	}
}

func localFunction(n ir.Node, fn *ir.Func) bool {
	x, ok := n.(*ir.Name)
	return ok && x.Class == ir.PAUTO && x.Curfn == fn && !x.AutoTemp() && !x.IsClosureVar() && !x.Addrtaken() &&
		x.Type() != nil && x.Type().Kind() == types.TFUNC && !x.Type().HasShape()
}

// Only erase stores whose inputs are inert and whose destinations
// cannot be observed except through the recorded call operands.
func (s *functionSites) store(lhs, rhs ir.Nodes, init ir.Nodes) bool {
	if len(lhs) == 0 || len(lhs) != len(rhs) {
		return false
	}
	for _, n := range init {
		d, ok := n.(*ir.Decl)
		if !ok || d.Op() != ir.ODCL || !slices.Contains(lhs, ir.Node(d.X)) {
			return false
		}
	}
	for i, x := range lhs {
		if !localFunction(x, s.fn) {
			return false
		}
		y := rhs[i]
		if y == nil {
			continue
		}
		if len(y.Init()) != 0 || !types.Identical(x.Type(), y.Type()) {
			return false
		}
		y = callbackValue(y)
		if ir.IsNil(y) || y == s.callback || localFunction(y, s.fn) {
			continue
		}
		name, ok := y.(*ir.Name)
		if !ok || !directFunction(name) {
			return false
		}
	}
	return true
}

func (s *functionSites) scan(n ir.Node) bool {
	switch v := n.(type) {
	case *ir.Name:
		if localFunction(v, s.fn) {
			s.keep.Add(v)
		}
		return false
	case *ir.ClosureExpr:
		for _, x := range v.Func.ClosureVars {
			if localFunction(x.Canonical(), s.fn) {
				s.keep.Add(x.Canonical())
			}
		}
	case *ir.AssignStmt:
		if localFunction(v.X, s.fn) && v.Op() == ir.OAS && s.store(ir.Nodes{v.X}, ir.Nodes{v.Y}, v.Init()) {
			s.writes[v] = true
			return false
		}
	case *ir.AssignListStmt:
		if v.Op() == ir.OAS2 && s.store(v.Lhs, v.Rhs, v.Init()) {
			s.writes[v] = true
			return false
		}
	case *ir.CallExpr:
		if v.Op() != ir.OCALLFUNC || v.RType != nil || v.DeferAt != nil || len(v.KeepAlive) != 0 {
			break
		}
		record := func(slot *ir.Node) {
			if localFunction(*slot, s.fn) {
				s.points[v] = nil
				s.uses = append(s.uses, functionUse{call: v, slot: slot, x: (*slot).(*ir.Name)})
			}
		}
		record(&v.Fun)
		for i := range v.Args {
			record(&v.Args[i])
		}
		return ir.DoChildrenWithHidden(v, func(child ir.Node) bool {
			return !localFunction(child, s.fn) && s.scan(child)
		})
	}
	return ir.DoChildrenWithHidden(n, s.scan)
}

func functionOrigin(n ir.Node, x *ir.Name) *ir.Name {
	y := copiedName(n, x)
	if y != nil && (y.Class == ir.PFUNC || y.Class == ir.PPARAM) {
		return y
	}
	return nil
}

func (s *functionSites) resolve(r *reachingValues) {
	r.positions = r.flow.writePositions(r.entry, func(x *ir.Name) bool { return localFunction(x, s.fn) })
	r.parent = r.flow.predecessorTree(r.entry)
	for i := range s.uses {
		use := &s.uses[i]
		p := s.points[use.call]
		if s.keep.Has(use.x) || p == nil || r.parent[p] == nil {
			s.keep.Add(use.x)
			continue
		}
		use.target = r.candidate(p, use.x, functionOrigin)
		if use.target == nil || use.target.Class == ir.PPARAM && use.target != s.callback {
			s.keep.Add(use.x)
			continue
		}
		use.proof = r.require(r.need(p, use.x, valueGoal{target: use.target}))
	}
	r.solve()
	for _, use := range s.uses {
		if use.proof == nil || use.proof.failed || use.slot == &use.call.Fun && use.target.Type().NumResults() > 1 &&
			use.call.Type() != use.x.Type().ResultsTuple() {
			s.keep.Add(use.x)
		}
	}
	s.retainCopies()
	for _, use := range s.uses {
		if s.keep.Has(use.x) {
			continue
		}
		if use.slot == &use.call.Fun && use.target.Type().NumResults() > 1 {
			use.call.SetType(use.target.Type().ResultsTuple())
		}
		*use.slot = use.target
	}
	eraseBindingStores(s.fn, s.writes)
	s.fn.Dcl = slices.DeleteFunc(s.fn.Dcl, func(x *ir.Name) bool { return localFunction(x, s.fn) && !s.keep.Has(x) })
}

// A function may also have unrelated bindings whose lifetime depends on
// a later pass, such as cancellation handles or guarded callbacks. Keep
// each unresolved binding and every store connected to it. A parallel
// assignment is one unit, even if only one operand remains unresolved.
func (s *functionSites) retainCopies() {
	if len(s.keep) == 0 {
		return
	}
	stores := make(map[*ir.Name]ir.Nodes)
	for stmt := range s.writes {
		ir.Visit(stmt, func(n ir.Node) {
			if localFunction(n, s.fn) {
				x := n.(*ir.Name)
				stores[x] = append(stores[x], stmt)
			}
		})
	}
	var work []*ir.Name
	for x := range s.keep {
		work = append(work, x)
	}
	for len(work) > 0 {
		x := work[len(work)-1]
		work = work[:len(work)-1]
		for _, stmt := range stores[x] {
			if !s.writes[stmt] {
				continue
			}
			delete(s.writes, stmt)
			ir.Visit(stmt, func(n ir.Node) {
				if localFunction(n, s.fn) {
					y := n.(*ir.Name)
					if !s.keep.Has(y) {
						s.keep.Add(y)
						work = append(work, y)
					}
				}
			})
		}
	}
}

// Only proved, side-effect-free handle and function copies qualify.
func eraseBindingStores(fn *ir.Func, writes map[ir.Node]bool) {
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if writes[n] {
			return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), nil))
		}
		// Delete resolved bindings from statement lists. Retaining an
		// empty block there hides straight-line definitions from later
		// analyses, including the proof of inert package initializers.
		// A single statement slot (such as a loop post) still needs
		// the empty statement above.
		statementLists(n, func(body *ir.Nodes) {
			*body = slices.DeleteFunc(*body, func(stmt ir.Node) bool { return writes[stmt] })
		})
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	edit(fn)
}
