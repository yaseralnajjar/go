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

// A fresh result describes a single allocation. Plain siblings can
// precede or follow the string, so the signature identifies its slot
// without an additional export field. A second header needs its own
// provenance and drop obligation.
func tupleStringIndex(sig *types.Type) int {
	if sig.NumResults() < 2 || sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() {
		return -1
	}
	index := -1
	for i, f := range sig.Results() {
		if plainResult(f.Type) {
			continue
		}
		if index != -1 || !f.Type.IsString() {
			return -1
		}
		index = i
	}
	return index
}

func ownedTextIndex(fn *ir.Func) int {
	if fn == nil || typecheck.Target.OwnershipSummaries[fn].Result != freshResult {
		return -1
	}
	if freshStringType(fn.Type()) {
		return 0
	}
	return tupleStringIndex(fn.Type())
}

func ownedTextTuple(fn *ir.Func) bool {
	return fn != nil && fn.Type().NumResults() > 1 && ownedTextIndex(fn) >= 0
}

// Bind the header only after one verified evaluation of the call.
// Reading a temporary from another slot, reusing a live destination
// or forgetting a discard would lose the unique cleanup obligation.
func tupleTextOwner(as *ir.AssignListStmt) *ir.Name {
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
	i := ownedTextIndex(fn)
	x, ok := as.Lhs[i].(*ir.Name)
	if !ok || ir.IsBlank(x) || x.Class != ir.PAUTO || x.Defn != as || x.Curfn == nil || x.IsClosureVar() || x.Addrtaken() || !types.Identical(x.Type(), fn.Type().Result(i).Type) || !verifiedAssignmentTemps(x.Curfn, fn.Type(), inner, as) {
		return nil
	}
	return x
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
func bindTextReturn(fn *ir.Func, ret *ir.ReturnStmt) ir.Node {
	as := ir.NewAssignListStmt(ret.Pos(), ir.OAS2, nil, ret.Results)
	as.Def = true
	for _, f := range fn.Type().Results() {
		as.Lhs.Append(declareOwnerSlot(fn, as, f.Type))
	}
	ret.Results = slices.Clone(as.Lhs)
	return ir.NewBlockStmt(ret.Pos(), ir.Nodes{typecheck.Stmt(as), ret})
}
