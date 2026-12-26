// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// A scalarPlan replaces a zero-filled allocation with one temporary per
// observed scalar. No backing storage is necessary if every access has a
// known offset and the program never observes an address.
type scalarPlan struct {
	def              *ir.AssignStmt
	length, capacity int64
	uses             ir.Nodes
}

// A verified fixed slice factory consists only of a zeroed allocation
// and its header. A fresh pointer result has no such purity guarantee,
// so require its complete local body.
func scalarCandidate(owner frameOwner) *scalarPlan {
	def, ok := owner.def.(*ir.AssignStmt)
	if !ok {
		return nil
	}
	for _, init := range def.Init() {
		decl, ok := init.(*ir.Decl)
		if !ok || decl.X != def.X || len(init.Init()) != 0 {
			return nil
		}
	}
	call, ok := def.Y.(*ir.CallExpr)
	if !ok || len(call.Args) != 0 || len(call.Init()) != 0 {
		return nil
	}
	f, ok := call.Fun.(*ir.Name)
	if !ok || f.Func == nil {
		return nil
	}
	if call.Type().IsSlice() {
		fact, ok := fixedCallee(call)
		// The compiler itself disables inlining for split results to
		// keep the checked convention out of the public inline body.
		if !ok || (f.Func.Pragma&ir.Noinline != 0 && fact.SliceField == 0) ||
			owner.length != int64(fact.SliceLen) || owner.bytes != int64(fact.SliceCap*fact.ElemBytes) {
			return nil
		}
		return &scalarPlan{def: def, length: owner.length, capacity: int64(fact.SliceCap)}
	}
	if !concreteBody(f.Func) || f.Func.Pragma&ir.Noinline != 0 || len(f.Func.Body) != 1 {
		return nil
	}
	ret, ok := f.Func.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return nil
	}
	v := ret.Results[0]
	plan := &scalarPlan{def: def}
	if borrowRuntimeCall(v) != "ownershipAlloc" || len(v.Init()) != 0 {
		return nil
	}
	argv := v.(*ir.CallExpr).Args
	if len(argv) != 1 || len(argv[0].Init()) != 0 || bound(argv[0], -1) != owner.bytes {
		return nil
	}
	if t := call.Type().Elem(); t.IsArray() {
		plan.length = t.NumElem()
	}
	return plan
}

// scalarize runs after the frame audit. Collect all uses before editing
// anything. A single borrow, move, variable index or address-taking use
// disqualifies the whole allocation, including all of its releases.
func (a *fixedAudit) scalarize(fn *ir.Func) {
	plans := make(map[*ir.Name]*scalarPlan)
	for p, owner := range a.owners {
		if a.moves[p] == nil && a.storage[p] == nil {
			if plan := scalarCandidate(owner); plan != nil {
				plans[p] = plan
			}
		}
	}
	if len(plans) == 0 {
		return
	}
	var visit func(ir.Node, ir.Node)
	visit = func(n, parent ir.Node) {
		if p, ok := n.(*ir.Name); ok {
			if plan := plans[p]; plan != nil && parent != plan.def {
				if decl, ok := parent.(*ir.Decl); !ok || decl.X != p {
					delete(plans, p)
				}
			}
			return
		}
		if len(n.Init()) == 0 && parent.Op() != ir.OADDR {
			if p := scalarBase(n); plans[p] != nil {
				plan := plans[p]
				plan.uses = append(plan.uses, n)
				return
			}
		}
		ir.DoChildrenWithHidden(n, func(child ir.Node) bool { visit(child, n); return false })
	}
	for _, n := range fn.Body {
		visit(n, fn)
	}
	if len(plans) == 0 {
		return
	}

	// Create temporaries in declaration and first-use order. Restrict
	// extra stack pressure even when a body contains many large arrays.
	const maxTemps = 32
	budget := maxTemps
	edits := make(map[ir.Node]ir.Node)
	ir.VisitList(fn.Body, func(n ir.Node) {
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			return
		}
		p, _ := as.X.(*ir.Name)
		plan := plans[p]
		if plan == nil || plan.def != as {
			return
		}
		plan.replace(fn, p, edits, &budget)
	})
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if replacement := edits[n]; replacement != nil {
			return replacement
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	ir.EditChildrenWithHidden(fn, edit)
	// Only declarations may mention a removed binding, even in hidden
	// operands, statement initializers, and compiler-generated cleanup.
	var check func(ir.Node) bool
	check = func(n ir.Node) bool {
		if d, ok := n.(*ir.Decl); ok && len(d.Init()) == 0 {
			return false
		}
		if p, ok := n.(*ir.Name); ok {
			if plan := plans[p]; plan != nil && edits[plan.def] != nil {
				reject(p, "scalar replacement left a reference to eliminated storage")
				return true
			}
			return false
		}
		return ir.DoChildrenWithHidden(n, check)
	}
	check(fn)
}

// Recognize only leaf projections, including the implicit dereference
// inserted by the frontend for an array pointer.
func scalarBase(n ir.Node) *ir.Name {
	var x ir.Node
	switch v := n.(type) {
	case *ir.CallExpr:
		if borrowRuntimeCall(v) != "ownershipFree" || len(v.Args) != 2 {
			return nil
		}
		x = v.Args[0]
		if x.Op() == ir.OSPTR {
			x = x.(*ir.UnaryExpr).X
		}
	case *ir.UnaryExpr:
		if n.Op() != ir.OLEN && n.Op() != ir.OCAP {
			return nil
		}
		x = v.X
	case *ir.StarExpr:
		if !scalar(n.Type()) {
			return nil
		}
		x = v.X
	case *ir.IndexExpr:
		if n.Op() != ir.OINDEX || !scalar(n.Type()) || len(v.Index.Init()) != 0 || bound(v.Index, -1) < 0 {
			return nil
		}
		x = v.X
		if d, ok := x.(*ir.StarExpr); ok && len(d.Init()) == 0 {
			x = d.X
		}
	default:
		return nil
	}
	p, _ := x.(*ir.Name)
	return p
}

func (s *scalarPlan) replace(fn *ir.Func, p *ir.Name, edits map[ir.Node]ir.Node, budget *int) {
	indices := make(map[int64]*ir.Name)
	for _, v := range s.uses {
		switch v := v.(type) {
		case *ir.IndexExpr:
			i := bound(v.Index, -1)
			// Preserve a possible bounds failure.
			if i >= s.length {
				return
			}
			indices[i] = nil
		case *ir.StarExpr:
			indices[0] = nil
		}
	}
	if len(indices) > *budget {
		return
	}
	*budget -= len(indices)
	pos := s.def.Pos()
	init := ir.TakeInit(s.def)
	for _, v := range s.uses {
		switch v.Op() {
		case ir.OCALLFUNC:
			edits[v] = typecheck.Stmt(ir.NewBlockStmt(v.Pos(), nil))
		case ir.OLEN, ir.OCAP:
			size := s.length
			if v.Op() == ir.OCAP {
				size = s.capacity
			}
			edits[v] = ir.NewBasicLit(v.Pos(), v.Type(), constant.MakeInt64(size))
		case ir.ODEREF, ir.OINDEX:
			i := int64(0)
			if v.Op() == ir.OINDEX {
				i = bound(v.(*ir.IndexExpr).Index, -1)
			}
			if indices[i] == nil {
				indices[i] = typecheck.TempAt(pos, fn, v.Type())
				init = append(init, typecheck.Stmt(ir.NewAssignStmt(pos, indices[i], nil)))
			}
			edits[v] = indices[i]
		}
	}
	edits[s.def] = typecheck.Stmt(ir.NewBlockStmt(pos, init))
	if base.Flag.LowerM > 1 {
		base.WarnfAt(pos, "ownership: scalarized %v (%d slots)", p, len(indices))
	}
}
