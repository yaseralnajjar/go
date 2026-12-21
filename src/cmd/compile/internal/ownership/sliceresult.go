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

// Unlike a view, a fresh slice has no source parameter. Unlike a
// clone, it promises no relationship between input and output lengths.
func ownedSliceSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if fn.Wrapper() || fn.OClosure != nil || fn.Sym().Linkname != "" || sig.HasShape() || sig.IsVariadic() || sig.Recv() != nil ||
		sig.NumResults() != 1 || sig.Result(0).Sym != nil || !fixedSlice(sig.Result(0).Type) {
		return false
	}
	for _, f := range sig.Params() {
		if !scalar(f.Type) && !view(f.Type) {
			return false
		}
	}
	return true
}

func returnsOwnedSlice(fn *ir.Func) bool {
	return fn != nil && typecheck.Target.OwnershipSummaries[fn].Result == ownedSliceResult
}

func ownedSliceCall(call *ir.CallExpr) bool {
	fn := directTarget(call)
	return returnsOwnedSlice(fn) && ownedSliceSignature(fn) && !call.GoDefer && !call.IsDDD && len(call.Init()) == 0 &&
		len(call.Args) == fn.Type().NumParams() && types.Identical(call.Type(), fn.Type().Result(0).Type)
}

// The existing frame analysis checks the acquisitions, growth and
// exits. Only nominate direct returns of local declarations here.
// Require a distinct allocation proof at every return, including
// returns inside loops and branches.
func ownedSliceCandidate(fn *ir.Func) bool {
	if !concreteBody(fn) || !ownedSliceSignature(fn) {
		return false
	}
	found := false
	bad := ir.Any(fn, func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.GoDeferStmt, *ir.ClosureExpr:
			return true
		case *ir.ReturnStmt:
			if len(n.Results) != 1 {
				return true
			}
			p, ok := n.Results[0].(*ir.Name)
			if !ok || p.Curfn != fn || p.Class != ir.PAUTO || p.Addrtaken() || p.IsClosureVar() {
				return true
			}
			if zeroSliceLocal(p) {
				found = true
				return false
			}
			as, ok := p.Defn.(*ir.AssignStmt)
			if !ok || as.X != p || !as.Def || as.Y == nil {
				return true
			}
			found = true
			return as.Y.Op() != ir.OMAKESLICE && as.Y.Op() != ir.OCALLFUNC
		}
		return false
	})
	return found && !bad
}

// An escaping result can change the stack growth strategy in ordinary
// Go. Keep capacity unobservable on both sides of the call, including
// through copies and projected views.
func sliceResultCaps(fn *ir.Func, private map[*ir.Name]bool, transferred *ir.NameSet) bool {
	found := false
	ir.VisitList(fn.Body, func(n ir.Node) {
		var p *ir.Name
		switch v := n.(type) {
		case *ir.ReturnStmt:
			if returnsOwnedSlice(fn) && len(v.Results) == 1 {
				p, _ = v.Results[0].(*ir.Name)
				if p != nil {
					transferred.Add(p)
				}
			}
		case *ir.AssignStmt:
			if call, ok := v.Y.(*ir.CallExpr); ok && ownedSliceCall(call) {
				p, _ = v.X.(*ir.Name)
			}
		}
		if p != nil {
			private[p] = true
			found = true
		}
	})
	return found
}

func (c *checker) transferSlice(ret *ir.ReturnStmt) ir.Node {
	if len(ret.Results) != 1 || len(ret.Init()) != 0 || len(c.defers) != 0 {
		reject(ret, "slice transfer requires a direct return")
		return ret
	}
	p, ok := ret.Results[0].(*ir.Name)
	record := c.growing[p]
	if !ok || !c.resultSlices.Has(p) || c.frame[p] == nil || c.live[p] <= 0 || record == nil || !slices.Contains(c.heap, p) || c.retainedSlices[p] || c.pinned[p] {
		reject(ret, "cannot return a slice borrow or an unverified backing array")
		return ret
	}
	pos := ret.Pos()
	elem := p.Type().Elem()
	fn := typecheck.LookupRuntime("ownershipReturnSlice", elem, record.Type(), elem)
	ret.Results[0] = typecheck.Call(pos, fn, ir.Nodes{p, typecheck.NodAddr(record), ir.NewUintptr(pos, elem.Size())}, false)
	drops := c.cleanup(pos, frameExit(p))
	if len(drops) == 0 {
		return ret
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, append(drops, ret)))
}

// Reconstruct the transfer from the final IR. The result must use
// precisely the storage record seeded by the allocation and updated at
// every growth. flow independently checks liveness and the drop suffix.
func (a *fixedAudit) returnedSlice(ret *ir.ReturnStmt) *ir.Name {
	if !returnsOwnedSlice(a.viewCaller) || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return nil
	}
	call, ok := ret.Results[0].(*ir.CallExpr)
	if !ok || !plainRuntimeCall(call, "ownershipReturnSlice", 3) {
		return nil
	}
	p, ok := call.Args[0].(*ir.Name)
	if !ok || a.stackGrowth.Has(p) || a.owners[p].def == nil || a.storage[p] == nil || !types.Identical(p.Type(), call.Type()) ||
		!types.Identical(p.Type(), a.viewCaller.Type().Result(0).Type) {
		return nil
	}
	addr, ok := call.Args[1].(*ir.AddrExpr)
	width := call.Args[2]
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 || addr.X != a.storage[p] ||
		!width.Type().IsUintptr() || len(width.Init()) != 0 || bound(width, -1) != p.Type().Elem().Size() {
		return nil
	}
	return p
}
