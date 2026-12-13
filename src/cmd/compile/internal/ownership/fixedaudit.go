// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Reconstruct ownership from the lowered declarations and certified callees.
// A binding has a single definition at function scope. The ordered list of
// reached definitions is therefore also the list of outstanding allocations.
type frameOwner struct {
	def   *ir.AssignStmt
	bytes int64
}

type fixedAudit struct {
	owners     map[*ir.Name]frameOwner
	statements map[ir.Node]ir.Node
	mixed      bool
	defined    map[*ir.Name]bool
	exits      int
	loops      int
	problem    string
	at         ir.Node
}

func checkFixedConsumers(pkg *ir.Package) {
	for _, fn := range pkg.Funcs {
		calls := pkg.OwnershipFrameCalls[fn]
		if len(calls) == 0 {
			// Inlining and other rewrites can introduce a call in a function
			// the source checker never recorded. Check those bodies as well.
			var a fixedAudit
			if !a.uses(fn, nil) {
				reject(a.at, "frame audit: "+a.problem)
			}
			continue
		}
		delete(pkg.OwnershipFrameCalls, fn)
		if !fixedHost(fn) {
			reject(fn, "invalid fixed slice consumer")
			continue
		}
		a := fixedAudit{owners: make(map[*ir.Name]frameOwner), defined: make(map[*ir.Name]bool)}
		var oracle ir.ReassignOracle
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
			if !fixedAcquisition(fn, as, p, call) || calls[call] != p || a.owners[p].def != nil {
				reject(as, "frame audit: invalid allocation binding")
				continue
			}
			var bytes int64
			switch {
			case p.Type().IsSlice():
				fact, ok := fixedCallee(call)
				if !ok {
					reject(as, "frame audit: missing fixed slice certificate")
					continue
				}
				bytes = int64(fact.SliceCap * fact.ElemBytes)
			case p.Type().IsPtr():
				if !a.mixed {
					oracle.Init(fn)
					a.mixed = true
				}
				if !pointerFactory(call, false) || oracle.Reassigned(p) {
					reject(as, "frame audit: invalid fresh pointer acquisition")
					continue
				}
				bytes = p.Type().Elem().Size()
			default:
				reject(as, "frame audit: unsupported allocation kind")
				continue
			}
			a.owners[p] = frameOwner{as, bytes}
			if base.Flag.LowerM > 1 {
				base.WarnfAt(as.Pos(), "ownership: verified allocation of %d bytes for %v", bytes, p)
			}
		}
		if len(a.owners) != len(calls) {
			reject(fn, "frame audit: acquisition was removed or moved")
			continue
		}
		if a.uses(fn, nil) {
			a.flow(fn.Body, nil, true)
		}
		if a.problem != "" {
			reject(a.at, "frame audit: "+a.problem)
			continue
		}
		if base.Errors() == 0 && base.Flag.LowerM > 1 {
			base.WarnfAt(fn.Pos(), "ownership: verified %d fixed allocations in %v on %d exits", len(a.owners), fn, a.exits)
		}
	}
	for fn := range pkg.OwnershipFrameCalls {
		reject(fn, "fixed slice consumer disappeared during compilation")
	}
}

func fixedAcquisition(fn *ir.Func, as *ir.AssignStmt, p *ir.Name, call *ir.CallExpr) bool {
	return call.NoInline && p.Curfn == fn && p.Class == ir.PAUTO && p.Defn == as &&
		!p.Addrtaken() && p.Esc() != ir.EscHeap && types.Identical(p.Type(), call.Type())
}

func (a *fixedAudit) fail(n ir.Node, msg string) {
	if a.problem == "" {
		a.at = n
		a.problem = msg
	}
}

// A release cannot be hidden in an initializer or evaluated as part of
// another expression. Only statement lists traversed by flow may contain it.
func (a *fixedAudit) recordStatements(parent ir.Node, list ir.Nodes) {
	for _, n := range list {
		a.statements[n] = parent
	}
}

func (a *fixedAudit) uses(n, parent ir.Node) bool {
	if len(a.owners) != 0 {
		if a.statements == nil {
			a.statements = make(map[ir.Node]ir.Node)
		}
		switch s := n.(type) {
		case *ir.Func:
			a.recordStatements(n, s.Body)
		case *ir.BlockStmt:
			a.recordStatements(n, s.List)
		case *ir.IfStmt:
			a.recordStatements(n, s.Body)
			a.recordStatements(n, s.Else)
		case *ir.ForStmt:
			a.recordStatements(n, s.Body)
		case *ir.RangeStmt:
			a.recordStatements(n, s.Body)
		}
	}
	if name := borrowRuntimeCall(n); a.mixed && name != "" && name != "ownershipFree" && name != "ownershipWrite" {
		a.fail(n, "unexpected runtime call in allocation frame")
		return false
	}
	if borrowRuntimeCall(n) == "ownershipFree" {
		call := n.(*ir.CallExpr)
		if len(call.Args) != 0 && call.Args[0].Op() == ir.OSPTR {
			addr := call.Args[0].(*ir.UnaryExpr)
			if p, ok := addr.X.(*ir.Name); !ok || a.owners[p].def == nil {
				a.fail(n, "fixed slice release without a verified acquisition")
				return false
			}
		}
		if len(a.owners) != 0 && a.statements[n] != parent {
			a.fail(n, "fixed slice release outside an audited statement list")
			return false
		}
	}
	if len(a.owners) != 0 {
		for _, init := range n.Init() {
			if init.Op() != ir.ODCL && init.Op() != ir.OAS && init.Op() != ir.OAS2 {
				a.fail(init, "unsupported fixed slice statement initializer")
				return false
			}
		}
		switch n.Op() {
		case ir.ORETURN, ir.OBREAK, ir.OCONTINUE, ir.OBLOCK, ir.OIF, ir.OFOR, ir.ORANGE, ir.OSWITCH, ir.OSELECT:
			if a.statements[n] != parent {
				a.fail(n, "fixed slice control flow outside an audited statement list")
				return false
			}
		case ir.OINLCALL:
			a.fail(n, "unsupported inlined control flow in fixed slice consumer")
			return false
		}
	}
	if as, ok := n.(*ir.AssignStmt); ok {
		if p, ok := as.X.(*ir.Name); ok && a.owners[p].def == as {
			if _, top := parent.(*ir.Func); !top || a.defined[p] {
				a.fail(n, "repeated or nested allocation acquisition")
				return false
			}
			// The destination does not own the result while the right-hand
			// side or its statement initializers are still evaluating.
			for _, init := range as.Init() {
				if !a.uses(init, as) {
					return false
				}
			}
			if as.Y != nil && !a.uses(as.Y, as) {
				return false
			}
			a.defined[p] = true
			return true
		}
	}
	if p, ok := n.(*ir.Name); ok && a.owners[p].def != nil {
		if _, decl := parent.(*ir.Decl); !decl && !a.defined[p] {
			a.fail(n, "owner used before acquisition")
			return false
		}
		if allowedFrameUse(p, parent, a.owners[p].def) {
			return true
		}
		a.fail(parent, "unsupported use of a fixed allocation owner")
		return false
	}
	switch n.Op() {
	case ir.OCALLFUNC, ir.OCALLMETH, ir.OCALLINTER, ir.OINLCALL:
		if n.Type() == nil {
			break
		}
		needsOwner := n.Type().IsSlice()
		if len(a.owners) != 0 && n.Type().IsPtr() {
			call, ok := n.(*ir.CallExpr)
			if !ok {
				a.fail(n, "unsupported pointer call")
				return false
			}
			if relaySource(call) != nil {
				if a.owners[relayRoot(call)].def != nil && !borrowedRelayUse(n, parent) {
					a.fail(n, "pointer relay transfers a tracked owner")
					return false
				}
			} else {
				f, ok := call.Fun.(*ir.Name)
				needsOwner = ok && f.Class == ir.PFUNC && typecheck.Target.OwnershipSummaries[f.Func].Result == freshResult
				if !needsOwner {
					a.fail(n, "uncertified pointer call in allocation frame")
					return false
				}
			}
		}
		if !needsOwner {
			break
		}
		as, ok := parent.(*ir.AssignStmt)
		if !ok || as.Y != n {
			a.fail(n, "unbound fixed slice result")
			return false
		}
		p, ok := as.X.(*ir.Name)
		if !ok || a.owners[p].def != as {
			a.fail(n, "unverified fixed slice definition")
			return false
		}
	}
	if n.Op() == ir.OSPTR {
		if x := n.(*ir.UnaryExpr); x.X.Type().IsSlice() {
			if p, ok := x.X.(*ir.Name); ok && a.owners[p].def != nil {
				if call, ok := parent.(*ir.CallExpr); !ok || borrowRuntimeCall(call) != "ownershipFree" || len(call.Args) != 2 || call.Args[0] != n {
					a.fail(n, "fixed slice data escaped its release")
					return false
				}
			}
		}
	}
	return !ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return !a.uses(child, n) })
}

func (a *fixedAudit) free(n ir.Node, p *ir.Name) bool {
	if borrowRuntimeCall(n) != "ownershipFree" {
		return false
	}
	call := n.(*ir.CallExpr)
	if len(call.Init()) != 0 || len(call.Args) != 2 {
		return false
	}
	sig := call.Fun.Type()
	addr, size := call.Args[0], call.Args[1]
	if !validOwnedBytes(a.owners[p].bytes) || sig.NumParams() != 2 || sig.NumResults() != 0 || !sig.Param(1).Type.IsUintptr() ||
		!types.Identical(sig.Param(0).Type, types.NewPtr(p.Type().Elem())) ||
		len(size.Init()) != 0 || !size.Type().IsUintptr() || bound(size, -1) != a.owners[p].bytes {
		return false
	}
	if p.Type().IsPtr() {
		return addr == p
	}
	s, ok := addr.(*ir.UnaryExpr)
	return ok && s.Op() == ir.OSPTR && s.X == p && len(s.Init()) == 0 && types.Identical(s.Type(), sig.Param(0).Type)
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
				a.fail(n, "unexpected release")
				return false
			}
			for j, p := range live {
				if !a.free(body[i+len(live)-1-j], p) {
					a.fail(n, "incorrect release address, order or size")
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
							a.fail(r, "return reads storage after release")
							return false
						}
					}
					a.exits++
					return false
				}
			}
			a.fail(n, "allocation released before exit")
			return false
		}
		switch s := n.(type) {
		case *ir.AssignStmt:
			if p, ok := s.X.(*ir.Name); ok && a.owners[p].def == s {
				if !top {
					a.fail(s, "nested allocation acquisition")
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
			a.loops++
			a.flow(s.Body, live, false)
			a.loops--
		case *ir.RangeStmt:
			a.loops++
			a.flow(s.Body, live, false)
			a.loops--
		case *ir.Decl, *ir.AssignListStmt, *ir.AssignOpStmt, *ir.CallExpr:
			// These statements have no control-flow successors of their own.
		case *ir.BranchStmt:
			if a.loops == 0 || (s.Op() != ir.OBREAK && s.Op() != ir.OCONTINUE) || s.Label != nil {
				a.fail(n, "unsupported fixed slice control flow")
			}
			return false
		case *ir.ReturnStmt:
			if len(live) != 0 {
				a.fail(n, "return without releasing all owners")
			}
			return false
		default:
			a.fail(n, "unsupported fixed slice control flow")
			return false
		}
	}
	if top && len(live) > 0 {
		a.fail(body[len(body)-1], "missing release at fallthrough")
	}
	return true
}
