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

// Collect plain block definitions. An initializer or for-post statement has
// different execution and scope rules and cannot define a stored callback.
func planClosures(fn *ir.Func) map[*ir.Name]*ir.OwnershipClosure {
	if fn.OClosure != nil || fn.Type().HasShape() || fn.Dupok() || !slices.ContainsFunc(fn.Dcl, func(n *ir.Name) bool { return n.Class == ir.PAUTO && n.Type().Kind() == types.TFUNC }) {
		return nil
	}
	loopVars := closureLoopVars(fn)
	var assignments *ir.ReassignOracle
	reassigned := func(v *ir.Name) bool {
		if assignments == nil {
			assignments = new(ir.ReassignOracle)
			assignments.Init(fn)
		}
		return assignments.Reassigned(v)
	}
	var plans []*ir.OwnershipClosure
	var collect func(ir.Nodes)
	collect = func(list ir.Nodes) {
		for _, stmt := range list {
			switch n := stmt.(type) {
			case *ir.BlockStmt:
				collect(n.List)
			case *ir.IfStmt:
				collect(n.Body)
				collect(n.Else)
			case *ir.SwitchStmt:
				for _, cc := range n.Cases {
					collect(cc.Body)
				}
			case *ir.ForStmt:
				collect(n.Body)
			case *ir.RangeStmt:
				collect(n.Body)
			case *ir.AssignStmt:
				name, ok := n.X.(*ir.Name)
				lit, yes := n.Y.(*ir.ClosureExpr)
				if !ok || !yes || !n.Def || name.Defn != n || name.Curfn != fn || name.Class != ir.PAUTO ||
					name.AutoTemp() || name.Type().Sym() != nil || lit.Func.ClosureParent != fn || len(lit.Init()) != 0 {
					continue
				}
				if name.Addrtaken() {
					reject(n, "cannot take the address of a stored local closure")
					continue
				}
				if !callbackSignature(lit.Func) {
					reject(n, "stored local closure requires value parameters and at most one scalar result")
					continue
				}
				p := &ir.OwnershipClosure{Name: name, Definition: n, Literal: lit}
				if message := planCaptures(fn, p, loopVars, reassigned); message != "" {
					reject(n, message)
					continue
				}
				plans = append(plans, p)
			}
		}
	}
	collect(fn.Body)
	if len(plans) == 0 {
		return nil
	}
	bindings := make(map[*ir.Name]*ir.OwnershipClosure, len(plans))
	for _, p := range plans {
		bindings[p.Name] = p
	}
	if !closureUses(fn, bindings, nil) || !closureOrder(fn, bindings) {
		return nil
	}
	if typecheck.Target.OwnershipClosures == nil {
		typecheck.Target.OwnershipClosures = make(map[*ir.Func][]*ir.OwnershipClosure)
	}
	typecheck.Target.OwnershipClosures[fn] = plans
	for _, plan := range plans {
		if plan.Captures == nil {
			continue
		}
		if typecheck.Target.OwnershipBorrowEntries == nil {
			typecheck.Target.OwnershipBorrowEntries = make(map[*ir.Func]*ir.OwnershipClosure)
		}
		plan.BorrowSSAError = "entry was not verified"
		typecheck.Target.OwnershipBorrowEntries[plan.Literal.Func] = plan
	}
	return bindings
}

// ValueCapture reports whether a local closure can capture this value
// without extending any other allocation's lifetime. Walk rechecks it
// after escape analysis chooses the capture representation.
func ValueCapture(t *types.Type) bool {
	return scalar(t) || smallAggregate(t)
}

func callbackSignature(fn *ir.Func) bool {
	return fn.RangeParent == nil && callbackType(fn.Type())
}

func callbackType(t *types.Type) bool {
	return !t.HasShape() && callbackParameters(t)
}
func callbackParameters(t *types.Type) bool {
	if t.Kind() != types.TFUNC || t.Recv() != nil || t.IsVariadic() || t.NumResults() > 1 {
		return false
	}
	for i, p := range t.ParamsResults() {
		if !scalar(p.Type) && !(i < t.NumParams() && smallAggregate(p.Type)) {
			return false
		}
	}
	return true
}

// Freeze pointer captures before escape or loop rewriting can change their ABI.
func planCaptures(host *ir.Func, plan *ir.OwnershipClosure, loopVars map[*ir.Name]bool, reassigned func(*ir.Name) bool) string {
	const invalid = "stored local closure requires frame-local value captures or stable read-only pointers"
	fn := plan.Literal.Func
	if len(fn.ClosureVars) == 0 {
		return ""
	}
	caps := make(map[*ir.Name]bool)
	borrowed := make(map[*ir.Name]bool)
	for _, v := range fn.ClosureVars {
		outer := v.Outer
		if outer == nil || loopVars[outer] || outer.Curfn != host || outer.Class != ir.PAUTO && outer.Class != ir.PPARAM ||
			outer.AutoTemp() {
			return invalid
		}
		switch {
		case ValueCapture(outer.Type()):
		case pointer(outer.Type()) && initializedPointer(outer) && !reassigned(outer):
			borrowed[v] = true
		default:
			return invalid
		}
		caps[outer] = true
	}
	if len(borrowed) != 0 {
		if !readOnlyCaptures(fn, borrowed) {
			return "stored pointer capture requires a read-only scalar projection"
		}
		for _, v := range fn.ClosureVars {
			plan.Captures = append(plan.Captures, ir.OwnershipCapture{Inner: v, Outer: v.Outer, Type: v.Type()})
		}
	}
	if ir.Any(fn, func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.GoDeferStmt, *ir.ClosureExpr:
			return true
		case *ir.AddrExpr:
			v, _ := ir.OuterValue(n.X).(*ir.Name)
			return v != nil && caps[v.Canonical()]
		}
		return false
	}) {
		return invalid
	}
	return ""
}

func closureLoopVars(fn *ir.Func) map[*ir.Name]bool {
	vars := make(map[*ir.Name]bool)
	ir.VisitList(fn.Body, func(n ir.Node) {
		switch n := n.(type) {
		case *ir.RangeStmt:
			for _, dst := range []ir.Node{n.Key, n.Value} {
				if v, ok := dst.(*ir.Name); ok {
					vars[v] = true
				}
			}
		case *ir.ForStmt:
			ir.VisitList(n.Init(), func(s ir.Node) {
				if d, ok := s.(*ir.Decl); ok {
					vars[d.X] = true
				}
			})
		}
	})
	return vars
}

// CheckClosureUses repeats the source-use inventory after escape and loop
// rewriting. A new indirect use cannot acquire the permission of an old one.
func CheckClosureUses(fn *ir.Func, plans []*ir.OwnershipClosure) bool {
	bindings := make(map[*ir.Name]*ir.OwnershipClosure, len(plans))
	sites := make(map[*ir.CallExpr]*ir.OwnershipClosure)
	for _, p := range plans {
		bindings[p.Name] = p
		for _, c := range p.Calls {
			sites[c] = p
		}
	}
	if !closureUses(fn, bindings, sites) {
		return false
	}
	for _, p := range plans {
		// Dead-code elimination can remove an entire call between inventories.
		p.Calls = slices.DeleteFunc(p.Calls, func(c *ir.CallExpr) bool { return sites[c] != nil })
	}
	return true
}

func closureUses(fn *ir.Func, bindings map[*ir.Name]*ir.OwnershipClosure, sites map[*ir.CallExpr]*ir.OwnershipClosure) bool {
	literals := make(map[*ir.ClosureExpr]bool, len(bindings))
	for _, p := range bindings {
		literals[p.Literal] = true
	}
	defined := make(map[*ir.OwnershipClosure]bool)
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.Name:
			if bindings[n] != nil {
				reject(n, "stored local closure may only be called directly")
				return true
			}
		case *ir.Decl:
			if bindings[n.X] != nil {
				return false
			}
		case *ir.AssignStmt:
			name, _ := n.X.(*ir.Name)
			if p := bindings[name]; p != nil && p.Definition == n && n.Y == p.Literal && len(p.Literal.Init()) == 0 {
				if defined[p] {
					reject(n, "duplicate stored local closure definition")
					return true
				}
				defined[p] = true
				for _, init := range n.Init() {
					if visit(init) {
						return true
					}
				}
				return false
			}
		case *ir.ClosureExpr:
			if literals[n] {
				reject(n, "unexpected use of stored local closure literal")
				return true
			}
			for _, v := range n.Func.ClosureVars {
				if bindings[v.Canonical()] != nil {
					reject(n, "stored local closure cannot be captured")
					return true
				}
			}
		case *ir.GoDeferStmt:
			if ir.Any(n, func(v ir.Node) bool { name, _ := v.(*ir.Name); return bindings[name] != nil }) {
				reject(n, "stored local closure cannot be launched or deferred")
				return true
			}
		case *ir.CallExpr:
			name, _ := n.Fun.(*ir.Name)
			if p := bindings[name]; p != nil && n.Op() == ir.OCALLFUNC && n.RType == nil {
				if !defined[p] {
					reject(n, "stored local closure call precedes its verified definition")
					return true
				}
				if sites == nil {
					p.Calls = append(p.Calls, n)
				} else if sites[n] != p {
					reject(n, "unverified stored local closure call")
					return true
				} else {
					delete(sites, n)
				}
				for _, init := range n.Init() {
					if visit(init) {
						return true
					}
				}
				for _, arg := range n.Args {
					if visit(arg) {
						return true
					}
				}
				return false
			}
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for _, s := range fn.Body {
		if visit(s) {
			return false
		}
	}
	return true
}
