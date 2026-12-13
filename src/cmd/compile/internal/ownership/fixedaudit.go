// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"slices"
)

// Reconstruct ownership from the lowered declarations and certified callees.
// A binding has a single definition at function scope. The ordered list of
// reached definitions is therefore also the list of outstanding allocations.
type fixedAudit struct {
	defs    map[*ir.Name]*ir.AssignStmt
	sizes   map[*ir.Name]int64
	defined map[*ir.Name]bool
	exits   int
	problem string
	at      ir.Node
}

func checkFixedConsumers(pkg *ir.Package) {
	if len(pkg.OwnershipFixedCalls) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		calls := pkg.OwnershipFixedCalls[fn]
		if len(calls) == 0 {
			continue
		}
		if !fixedHost(fn) {
			reject(fn, "invalid fixed slice consumer")
			continue
		}
		a := fixedAudit{defs: make(map[*ir.Name]*ir.AssignStmt), sizes: make(map[*ir.Name]int64), defined: make(map[*ir.Name]bool)}
		for _, node := range fn.Body {
			as, ok := node.(*ir.AssignStmt)
			if !ok {
				continue
			}
			call, ok := as.Y.(*ir.CallExpr)
			p, local := as.X.(*ir.Name)
			if !ok || !local || calls[call] == nil {
				continue
			}
			fact, proven := fixedCallee(call)
			if !proven || !call.NoInline || calls[call] != p || p.Curfn != fn || p.Class != ir.PAUTO ||
				p.Defn != as || p.Addrtaken() || p.Esc() == ir.EscHeap || a.defs[p] != nil || !types.Identical(p.Type(), call.Type()) {
				reject(as, "invalid fixed slice acquisition")
				continue
			}
			a.defs[p] = as
			a.sizes[p] = int64(fact.SliceCap * fact.ElemBytes)
		}
		if len(a.defs) != len(calls) {
			reject(fn, "fixed slice acquisition was removed or moved")
			continue
		}
		if a.uses(fn, nil) {
			a.flow(fn.Body, nil, true)
		}
		if a.problem != "" {
			reject(a.at, a.problem)
			continue
		}
		if base.Errors() == 0 && base.Flag.LowerM > 1 {
			base.WarnfAt(fn.Pos(), "ownership: verified %d fixed slice acquisitions in %v on %d exits", len(a.defs), fn, a.exits)
		}
	}
}

func (a *fixedAudit) fail(n ir.Node, msg string) {
	if a.problem == "" {
		a.at = n
		a.problem = msg
	}
}

// A release cannot be hidden in an initializer or evaluated as part of
// another expression. Only statement lists traversed by flow may contain it.
func fixedStatement(parent, child ir.Node) bool {
	switch n := parent.(type) {
	case *ir.Func:
		return slices.Contains(n.Body, child)
	case *ir.BlockStmt:
		return slices.Contains(n.List, child)
	case *ir.IfStmt:
		return slices.Contains(n.Body, child) || slices.Contains(n.Else, child)
	case *ir.ForStmt:
		return slices.Contains(n.Body, child)
	case *ir.RangeStmt:
		return slices.Contains(n.Body, child)
	}
	return false
}

func (a *fixedAudit) uses(n, parent ir.Node) bool {
	if borrowRuntimeCall(n) == "ownershipFree" && !fixedStatement(parent, n) {
		a.fail(n, "fixed slice release in an expression")
		return false
	}
	for _, init := range n.Init() {
		if ir.Any(init, func(x ir.Node) bool { return borrowRuntimeCall(x) == "ownershipFree" }) {
			a.fail(init, "fixed slice release in an initializer")
			return false
		}
	}
	if as, ok := n.(*ir.AssignStmt); ok {
		if p, ok := as.X.(*ir.Name); ok && a.defs[p] == as {
			if _, top := parent.(*ir.Func); !top || a.defined[p] {
				a.fail(n, "repeated or nested fixed slice acquisition")
				return false
			}
			a.defined[p] = true
		}
	}
	if p, ok := n.(*ir.Name); ok && a.defs[p] != nil {
		if _, decl := parent.(*ir.Decl); !decl && !a.defined[p] {
			a.fail(n, "fixed slice used before acquisition")
			return false
		}
		switch x := parent.(type) {
		case *ir.AssignStmt:
			if x == a.defs[p] && x.X == p {
				return true
			}
		case *ir.Decl:
			if x.X == p {
				return true
			}
		case *ir.IndexExpr:
			if x.X == p {
				return true
			}
		case *ir.RangeStmt:
			if x.X == p {
				return true
			}
		case *ir.UnaryExpr:
			if x.Op() == ir.OLEN || x.Op() == ir.OCAP || x.Op() == ir.OSPTR {
				return true
			}
		case *ir.BinaryExpr:
			if (x.Op() == ir.OEQ || x.Op() == ir.ONE) && (ir.IsNil(x.X) || ir.IsNil(x.Y)) {
				return true
			}
		case *ir.CallExpr:
			if x.Op() == ir.OCALLFUNC {
				if f, ok := x.Fun.(*ir.Name); ok && f.Class == ir.PFUNC && f.Sym().Pkg != ir.Pkgs.Runtime {
					for i, arg := range x.Args {
						if arg == p && i < f.Type().NumParams() && types.Identical(f.Type().Param(i).Type, p.Type()) {
							return true
						}
					}
				}
			}
		}
		a.fail(parent, "unsupported use of a fixed slice owner")
		return false
	}
	if call, ok := n.(*ir.CallExpr); ok && call.Op() == ir.OCALLFUNC && call.Type() != nil && call.Type().IsSlice() {
		as, ok := parent.(*ir.AssignStmt)
		if !ok || as.Y != call {
			a.fail(n, "unbound fixed slice result")
			return false
		}
		p, ok := as.X.(*ir.Name)
		if !ok || a.defs[p] != as {
			a.fail(n, "unverified fixed slice definition")
			return false
		}
	}
	if n.Op() == ir.OSPTR {
		if x := n.(*ir.UnaryExpr); x.X.Type().IsSlice() {
			if p, ok := x.X.(*ir.Name); ok && a.defs[p] != nil {
				if call, ok := parent.(*ir.CallExpr); !ok || borrowRuntimeCall(call) != "ownershipFree" || len(call.Args) != 2 || call.Args[0] != n {
					a.fail(n, "fixed slice data escaped its release")
					return false
				}
			}
		}
	}
	return !ir.DoChildren(n, func(child ir.Node) bool { return !a.uses(child, n) })
}

func (a *fixedAudit) free(n ir.Node, p *ir.Name) bool {
	if borrowRuntimeCall(n) != "ownershipFree" {
		return false
	}
	call := n.(*ir.CallExpr)
	if len(call.Init()) != 0 || len(call.Args) != 2 {
		return false
	}
	addr, ok := call.Args[0].(*ir.UnaryExpr)
	size := call.Args[1]
	return ok && addr.Op() == ir.OSPTR && addr.X == p && len(addr.Init()) == 0 &&
		addr.Type().IsPtr() && types.Identical(addr.Type().Elem(), p.Type().Elem()) &&
		len(size.Init()) == 0 && size.Type().IsUintptr() && bound(size, -1) == a.sizes[p]
}

// flow reports whether execution can fall through this list. Acquisitions
// occur only at top level, so no branch join needs a dynamic drop flag.
func (a *fixedAudit) flow(body ir.Nodes, live []*ir.Name, top bool) bool {
	if a.problem != "" {
		return false
	}
	for i, n := range body {
		if borrowRuntimeCall(n) == "ownershipFree" {
			if len(live) == 0 || len(body)-i < len(live) {
				a.fail(n, "unexpected fixed slice release")
				return false
			}
			for j, p := range live {
				if !a.free(body[i+len(live)-1-j], p) {
					a.fail(n, "incorrect fixed slice release address, order or size")
					return false
				}
			}
			tail := body[i+len(live):]
			if top && len(tail) == 0 {
				a.exits++
				return false
			}
			if len(tail) != 0 {
				if r, ok := tail[0].(*ir.ReturnStmt); ok && len(r.Init()) == 0 {
					for _, v := range r.Results {
						p, ok := v.(*ir.Name)
						if !ok || !p.AutoTemp() || !scalar(p.Type()) {
							a.fail(r, "return reads storage after fixed slice release")
							return false
						}
					}
					a.exits++
					return false
				}
			}
			a.fail(n, "fixed slice released before exit")
			return false
		}
		switch s := n.(type) {
		case *ir.AssignStmt:
			if p, ok := s.X.(*ir.Name); ok && a.defs[p] == s {
				if !top {
					a.fail(s, "nested fixed slice acquisition")
					return false
				}
				live = append(live, p)
			}
		case *ir.BlockStmt:
			if !a.flow(s.List, live, false) {
				return false
			}
		case *ir.IfStmt:
			left := a.flow(s.Body, live, false)
			right := a.flow(s.Else, live, false)
			if !left && !right {
				return false
			}
		case *ir.ForStmt:
			a.flow(s.Body, live, false)
		case *ir.RangeStmt:
			a.flow(s.Body, live, false)
		case *ir.ReturnStmt:
			if len(live) != 0 {
				a.fail(n, "return without fixed slice release")
			}
			return false
		}
	}
	if top && len(live) > 0 {
		a.fail(body[len(body)-1], "missing fallthrough fixed slice release")
	}
	return true
}
