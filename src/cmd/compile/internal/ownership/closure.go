// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// Collect plain block definitions. An initializer or for-post statement has
// different execution and scope rules and cannot define a stored callback.
func planClosures(fn *ir.Func) map[*ir.Name]*ir.OwnershipClosure {
	if fn.OClosure != nil || fn.Type().HasShape() || fn.Dupok() {
		return nil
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
			case *ir.ForStmt:
				collect(n.Body)
			case *ir.RangeStmt:
				collect(n.Body)
			case *ir.AssignStmt:
				name, ok := n.X.(*ir.Name)
				lit, yes := n.Y.(*ir.ClosureExpr)
				if !ok || !yes || !n.Def || name.Defn != n || name.Curfn != fn || name.Class != ir.PAUTO ||
					name.AutoTemp() || name.Addrtaken() || name.Type().Sym() != nil || lit.Func.ClosureParent != fn ||
					len(lit.Init()) != 0 || len(lit.Func.ClosureVars) != 0 || !callbackSignature(lit.Func) {
					continue
				}
				plans = append(plans, &ir.OwnershipClosure{Name: name, Definition: n, Literal: lit})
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
	if !closureUses(fn, bindings, nil) {
		return nil
	}
	if typecheck.Target.OwnershipClosures == nil {
		typecheck.Target.OwnershipClosures = make(map[*ir.Func][]*ir.OwnershipClosure)
	}
	typecheck.Target.OwnershipClosures[fn] = plans
	return bindings
}

func callbackSignature(fn *ir.Func) bool {
	t := fn.Type()
	if t.IsVariadic() || t.HasShape() || t.NumResults() > 1 || fn.RangeParent != nil {
		return false
	}
	for _, p := range t.ParamsResults() {
		if !scalar(p.Type) {
			return false
		}
	}
	return true
}

// CheckClosureUses repeats the source-use inventory after escape and loop
// rewriting. A new indirect use cannot acquire the permission of an old one.
func CheckClosureUses(fn *ir.Func, plans []*ir.OwnershipClosure) bool {
	bindings := make(map[*ir.Name]*ir.OwnershipClosure, len(plans))
	sites := make(map[*ir.CallExpr]bool)
	for _, p := range plans {
		bindings[p.Name] = p
		for _, c := range p.Calls {
			sites[c] = true
		}
	}
	return closureUses(fn, bindings, sites)
}

func closureUses(fn *ir.Func, bindings map[*ir.Name]*ir.OwnershipClosure, sites map[*ir.CallExpr]bool) bool {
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
			if p := bindings[name]; p != nil && p.Definition == n && n.Y == p.Literal {
				for _, init := range n.Init() {
					if visit(init) {
						return true
					}
				}
				return visit(p.Literal)
			}
		case *ir.ClosureExpr:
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
				if sites == nil {
					p.Calls = append(p.Calls, n)
				} else if !sites[n] {
					reject(n, "unverified stored local closure call")
					return true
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
