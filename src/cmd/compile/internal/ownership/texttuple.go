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

// A fresh text contract applies to every string in the data results.
// The two private fields of a checked error are static metadata. Neither
// is an allocation, even when the caller binds or discards the error.
type textResults []*types.Field

func (r textResults) owns(i int) bool {
	return i >= 0 && i < len(r) && r[i].Type.IsString()
}

func tupleText(sig *types.Type, hasError, lowered bool) textResults {
	if sig.NumResults() < 2 || sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() {
		return nil
	}
	fields := sig.Results()
	if hasError {
		fields = errorPrefix(fields, lowered)
	}
	var text textResults
	for _, f := range fields {
		if f.Type.IsString() {
			text = fields
		} else if !plainResult(f.Type) {
			return nil
		}
	}
	return text
}

func ownedText(fn *ir.Func) textResults {
	if fn == nil {
		return nil
	}
	fact := typecheck.Target.OwnershipSummaries[fn]
	if fact.Result != freshResult {
		return nil
	}
	if freshStringType(fn.Type()) && !fact.ErrorResult {
		return fn.Type().Results()
	}
	return tupleText(fn.Type(), fact.ErrorResult, true)
}

func ownedTextTuple(fn *ir.Func) bool {
	return fn != nil && fn.Type().NumResults() > 1 && ownedText(fn) != nil
}

// Bind all headers only after one verified evaluation of the call.
// Reading a temporary from another slot, reusing a live destination
// or forgetting a discard would lose the unique cleanup obligation.
func tupleTextOwners(as *ir.AssignListStmt) []*ir.Name {
	if as == nil || as.Op() != ir.OAS2 || !as.Def || len(as.Rhs) < 2 || len(as.Rhs) != len(as.Lhs) {
		return nil
	}
	inner := resultCallInit(as.Rhs[0])
	if inner == nil || len(inner.Rhs) != 1 {
		return nil
	}
	call, ok := inner.Rhs[0].(*ir.CallExpr)
	if !ok || call.GoDefer || call.IsDDD || len(call.Init()) != 0 {
		return nil
	}
	fn := directTarget(call)
	if !ownedTextTuple(fn) || call.Fun != fn.Nname || call.Type() != fn.Type().ResultsTuple() || len(as.Rhs) != fn.Type().NumResults() {
		return nil
	}
	text := ownedText(fn)
	var owners []*ir.Name
	for i := range text {
		if !text.owns(i) {
			continue
		}
		x, ok := as.Lhs[i].(*ir.Name)
		if !ok || ir.IsBlank(x) || x.Class != ir.PAUTO || x.Defn != as || x.Curfn == nil || x.IsClosureVar() || x.Addrtaken() ||
			!types.Identical(x.Type(), text[i].Type) || slices.Contains(owners, x) {
			return nil
		}
		if len(owners) == 0 {
			if !verifiedAssignmentTemps(x.Curfn, fn.Type(), inner, as) {
				return nil
			}
		} else if x.Curfn != owners[0].Curfn {
			return nil
		}
		owners = append(owners, x)
	}
	return owners
}

// A full header copy preserves both the allocation base and the byte
// count. A substring cannot transfer its backing allocation this way.
func (c *checker) transferText(v ir.Node) *ir.Name {
	p, ok := v.(*ir.Name)
	if !ok || c.strings[p] == nil || c.live[p] <= 0 {
		reject(v, "cannot return a borrowed string")
		return nil
	}
	root := stringOwner(c.fn, p)
	if root == nil || c.live[root] <= 0 || !slices.Contains(c.heap, root) {
		reject(v, "cannot transfer a borrowed or incomplete string")
		return nil
	}
	return root
}

// Forwarding reuses the reader's original evaluation and temporary
// slots. Expose the ordinary assignment so both ends of the transfer
// go through the same lifetime checks as an explicit local binding.
func bindTextReturn(fn *ir.Func, ret *ir.ReturnStmt) *ir.BlockStmt {
	as := ir.NewAssignListStmt(ret.Pos(), ir.OAS2, nil, ret.Results)
	as.Def = true
	for _, f := range fn.Type().Results() {
		as.Lhs.Append(declareOwnerSlot(fn, as, f.Type))
	}
	ret.Results = slices.Clone(as.Lhs)
	return ir.NewBlockStmt(ret.Pos(), ir.Nodes{typecheck.Stmt(as), ret})
}
