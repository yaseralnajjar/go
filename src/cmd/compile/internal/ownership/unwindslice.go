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

// A slice can be nil on success. Keep failure out of band and require
// that each successful slice has its own verified allocation record.
func sliceSignal(fn *ir.Func) bool {
	return returnsOwnedSlice(fn) && ownedSliceSignature(fn)
}

func validSignal(fn *ir.Func, fact ir.OwnershipSummary) bool {
	if fact.Result != ownedSliceResult {
		return exportedSignal(fn, fact)
	}
	return types.IsExported(fn.Sym().Name) && !fn.Type().HasShape() &&
		(validOwnedSliceSignature(fn, fact, false) || validOwnedSliceSignature(fn, fact, true))
}

func failureBit(sig *types.Type) bool {
	return sig.NumResults() >= 2 && sig.Result(sig.NumResults()-1).Type == types.Types[types.TBOOL]
}

// Keep the frontend's simultaneous assignment. The extra temporary
// controls a guard before the assignment, then gets discarded. This
// preserves an existing destination even when a later result panics.
func bindSliceCalls(fn *ir.Func, guarded func(*ir.Func) bool) {
	rewriteStatements(fn, func(n ir.Node) ir.Nodes {
		switch as := n.(type) {
		case *ir.AssignStmt:
			call, ok := as.Y.(*ir.CallExpr)
			if !ok || !guarded(directTarget(call)) || !returnsOwnedSlice(directTarget(call)) {
				return nil
			}
			sig := call.Fun.Type()
			dst, ok := as.X.(*ir.Name)
			if !ok || dst.Defn != as || !as.Def || sig.NumResults() != 2 ||
				!types.Identical(call.Type(), sig.Result(0).Type) || !types.Identical(dst.Type(), call.Type()) {
				reject(as, "fallible slice call requires a fresh local")
				return nil
			}
			call.Reshape = false
			call.SetType(sig.ResultsTuple())
			tuple := ir.NewAssignListStmt(as.Pos(), ir.OAS2, ir.Nodes{dst, ir.BlankNode}, callValues(fn, call))
			tuple.Def = true
			tuple.SetInit(ir.TakeInit(as))
			dst.Defn = tuple
			return ir.Nodes{typecheck.Stmt(tuple)}
		case *ir.AssignListStmt:
			if as.Op() != ir.OAS2 || len(as.Rhs) < 2 {
				return nil
			}
			inner := resultCallInit(as.Rhs[0])
			if inner == nil || len(inner.Rhs) != 1 {
				return nil
			}
			target := directTarget(inner.Rhs[0])
			if !guarded(target) || !returnsOwnedSlice(target) {
				return nil
			}
			call := inner.Rhs[0].(*ir.CallExpr)
			sig := target.Type()
			count := len(as.Rhs)
			if !as.Def || !inner.Def || sig.NumResults() != count+1 || call.Type() == nil || !call.Type().IsFuncArgStruct() ||
				!slices.Equal(call.Type().Fields(), sig.Results()[:count]) || !verifiedTemps(fn, sig.Results()[:count], inner, as.Rhs) {
				reject(as, "invalid fallible slice result temporaries")
				return nil
			}
			call.Reshape = false
			call.SetType(sig.ResultsTuple())
			// The original temporaries may have the caller's concrete
			// types. Materialize the complete checked result tuple with
			// the callee's exact types, as for a single slice above.
			// Only the following assignment commits the conversions.
			as.Rhs = callValues(fn, call)
			as.Lhs.Append(ir.BlankNode)
		}
		return nil
	})
}

// A failure guard must finish before the caller can observe any of
// the results. The caller's live set still excludes every new owner.
func (c *checker) guardSliceResults(as, inner *ir.AssignListStmt) {
	last := len(inner.Lhs) - 1
	pos := as.Pos()
	if as.Lhs[last] != ir.BlankNode || as.Rhs[last] != inner.Lhs[last] || inner.Lhs[last].Type() != types.Types[types.TBOOL] {
		reject(as, "missing slice call failure result")
		return
	}
	call := inner.Rhs[0]
	target := directTarget(call)
	var body ir.Nodes
	cancel := typecheck.Target.OwnershipCancel[target]
	if cancel {
		body = c.cancellationExit(call)
		if body == nil {
			return
		}
	} else {
		body = c.unwind(as, panicOrigin{callee: target})
	}
	guard := ir.NewIfStmt(pos, inner.Lhs[last], body, nil)
	block := typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{inner, guard}))
	if cancel && c.cancellation != nil {
		c.cancellation[block] = cancelEdge{c.fn, call, target, slices.Clone(body)}
	}
	as.Rhs[0].(*ir.ConvExpr).SetInit(ir.Nodes{block})
}

// Before checking, the conversion holds just the call assignment.
// After checking, a fallible call must have exactly one failure guard.
func sliceCallInit(v ir.Node) *ir.AssignListStmt {
	if init := v.Init(); len(init) == 1 && init[0].Op() == ir.OBLOCK {
		return checkedSliceSignal(init[0].(*ir.BlockStmt))
	}
	return resultCallInit(v)
}

func sliceGuardBlock(as *ir.AssignListStmt) *ir.BlockStmt {
	if as == nil || len(as.Rhs) < 2 || len(as.Rhs[0].Init()) != 1 {
		return nil
	}
	b, _ := as.Rhs[0].Init()[0].(*ir.BlockStmt)
	return b
}

func checkedSliceSignal(b *ir.BlockStmt) *ir.AssignListStmt {
	as := checkedResultBlock(b)
	if as == nil || !ownedSignal(as) {
		return nil
	}
	return as
}

func guardedSlice(fn *ir.Func) bool {
	return typecheck.Target.OwnershipSummaries[fn].Unwinds || typecheck.Target.OwnershipCancel[fn]
}

func ownedSignal(as *ir.AssignListStmt) bool {
	if !as.Def || len(as.Init()) != len(as.Lhs) {
		return false
	}
	fn := directTarget(as.Rhs[0])
	if !guardedSlice(fn) || !sliceSignal(fn) {
		return false
	}
	for i, slot := range as.Lhs {
		decl, ok := as.Init()[i].(*ir.Decl)
		if !ok || decl.Op() != ir.ODCL || decl.X != slot || len(decl.Init()) != 0 || slot.(*ir.Name).Defn != as {
			return false
		}
	}
	return true
}
