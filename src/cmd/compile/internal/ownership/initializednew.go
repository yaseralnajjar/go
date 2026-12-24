// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// The reader expands new(value) to the address of a temporary initialized
// by value. Recognize just that private copy, never &local or &param.
func newInitializer(fn *ir.Func, v ir.Node) *ir.AssignStmt {
	addr, ok := v.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 2 || !pointer(addr.Type()) {
		return nil
	}
	tmp, ok := addr.X.(*ir.Name)
	if !ok || !tmp.AutoTemp() || tmp.Class != ir.PAUTO || tmp.Curfn != fn || tmp.Type() != addr.Type().Elem() || !plainResult(tmp.Type()) {
		return nil
	}
	decl, ok := addr.Init()[0].(*ir.Decl)
	if !ok || decl.Op() != ir.ODCL || decl.X != tmp || len(decl.Init()) != 0 {
		return nil
	}
	def, ok := addr.Init()[1].(*ir.AssignStmt)
	if !ok || def.Op() != ir.OAS || !def.Def || tmp.Defn != def || def.X != tmp || def.Y == nil || def.Y.Type() != tmp.Type() || len(def.Init()) != 0 {
		return nil
	}
	return def
}

// A pointer to a composite literal also creates a fresh copy. Only
// materialize a temporary once the entire assignment is admissible.
// Other address expressions, including &local, can never take this path.
func literalInitializer(v ir.Node) *ir.CompLitExpr {
	addr, ok := v.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OPTRLIT || addr.Prealloc != nil || len(addr.Init()) != 0 || !pointer(addr.Type()) {
		return nil
	}
	lit, ok := addr.X.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OARRAYLIT && lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 ||
		lit.Type() != addr.Type().Elem() || !smallAggregate(lit.Type()) {
		return nil
	}
	return lit
}

func lowerInitializers(fn *ir.Func, captures map[*ir.Name]bool, slots *ownerSlotPlan) []*ir.CallExpr {
	stores := storePlanner{fn: fn, captures: captures, slots: slots}
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		stores.header(stmt)
		if as, ok := stmt.(*ir.AssignListStmt); ok {
			if independentDecls(fn, as, nil) {
				return splitDecls(as)
			}
			if body := stores.mixed(as); len(body) != 0 {
				return body
			}
			if body := stores.stage(as); len(body) != 0 {
				return body
			}
		}
		if as, ok := stmt.(*ir.AssignStmt); ok {
			if body := splitReservation(fn, as); len(body) != 0 {
				return body
			}
		}
		if init := stageOperands(fn, stmt); len(init) != 0 {
			return init
		}
		return initializedNew(fn, stmt)
	})
	return stores.factories
}

// Evaluate each initializer before allocating or replacing any owner.
// For p = new(f(p)), the old p is live throughout f, including any panic.
// The final stores copy already evaluated pointer-free values and cannot
// fail. Keep the original assignment for the ordinary transfer checks.
func initializedNew(fn *ir.Func, stmt ir.Node) ir.Nodes {
	var lhs, rhs ir.Nodes
	var ret *ir.ReturnStmt
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		if n.Y == nil {
			return nil
		}
		lhs, rhs = ir.Nodes{n.X}, ir.Nodes{n.Y}
	case *ir.AssignListStmt:
		if n.Op() != ir.OAS2 || len(n.Lhs) != len(n.Rhs) {
			return nil
		}
		lhs, rhs = n.Lhs, n.Rhs
	case *ir.ReturnStmt:
		if len(n.Results) != 1 || len(n.Init()) != 0 {
			return nil
		}
		ret, rhs = n, n.Results
	default:
		return nil
	}
	if len(rhs) == 0 || rhs[0].Op() != ir.OADDR && rhs[0].Op() != ir.OPTRLIT {
		return nil
	}
	// A declaration has no effects. Never hoist an initializer past
	// executable code attached to an assignment.
	for _, init := range stmt.Init() {
		if init.Op() != ir.ODCL || len(init.Init()) != 0 {
			return nil
		}
	}
	for i, v := range rhs {
		if newInitializer(fn, v) == nil && literalInitializer(v) == nil {
			return nil
		}
		if ret == nil {
			x, ok := lhs[i].(*ir.Name)
			if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.Type() != v.Type() {
				return nil
			}
		}
	}
	var eval, stores ir.Nodes
	for i, v := range rhs {
		pos := v.Pos()
		def := newInitializer(fn, v)
		if def == nil {
			def = ir.NewAssignStmt(pos, ir.BlankNode, literalInitializer(v))
			bindOwnerSlot(fn, def, v.Type().Elem())
			typecheck.Stmt(def)
		} else {
			def.SetInit(ir.Nodes{v.Init()[0]})
		}
		eval = append(eval, def)
		alloc := typecheck.Expr(ir.NewUnaryExpr(pos, ir.ONEW, ir.TypeNode(v.Type().Elem())))
		if ret != nil {
			as := ir.NewAssignStmt(pos, ir.BlankNode, alloc)
			target := bindOwnerSlot(fn, as, v.Type())
			lhs = ir.Nodes{target}
			stmt = typecheck.Stmt(as)
			ret.Results[0] = target
		} else if as, ok := stmt.(*ir.AssignStmt); ok {
			as.Y = alloc
		} else {
			rhs[i] = alloc
		}
		store := ir.NewAssignStmt(pos, ir.NewStarExpr(pos, lhs[i]), def.X)
		stores = append(stores, typecheck.Stmt(store))
	}
	// Each initializer is now a private value. Give fresh owners
	// individual acquisition sites, as for a list of new(T) calls.
	// Reassignments still require a single simultaneous commit.
	out := eval
	if as, ok := stmt.(*ir.AssignListStmt); ok && freshDecls(fn, as) {
		out.Append(splitDecls(as)...)
	} else {
		out.Append(stmt)
	}
	out = append(out, stores...)
	if ret != nil {
		out = append(out, ret)
	}
	return out
}

type literalSnapshots struct {
	values *ir.AssignListStmt
}

// Evaluate plain fields in one parallel assignment. This leaves the
// ordering of calls relative to variable reads to walk, just like a
// composite literal. In particular a later call can change a global
// read by an earlier field, even across multiple nested links.
func (init *literalSnapshots) snapshot(fn *ir.Func, v ir.Node) *ir.Name {
	if init.values == nil {
		init.values = ir.NewAssignListStmt(v.Pos(), ir.OAS2, nil, nil)
	}
	x := typecheck.TempAt(v.Pos(), fn, v.Type())
	init.values.Lhs.Append(x)
	init.values.Rhs.Append(v)
	return x
}

func (init *literalSnapshots) emit(out *ir.Nodes) {
	if init.values != nil {
		out.Append(typecheck.Stmt(init.values))
	}
}

func (init *literalSnapshots) owner(fn *ir.Func, v ir.Node, lit *ir.CompLitExpr, out *ir.Nodes) *ir.Name {
	value := init.snapshot(fn, lit)
	alloc := ir.NewUnaryExpr(v.Pos(), ir.ONEW, ir.TypeNode(lit.Type()))
	as := ir.NewAssignStmt(v.Pos(), nil, alloc)
	p := bindOwnerSlot(fn, as, v.Type())
	out.Append(typecheck.Stmt(as))
	out.Append(typecheck.Stmt(ir.NewAssignStmt(v.Pos(), ir.NewStarExpr(v.Pos(), p), value)))
	return p
}
