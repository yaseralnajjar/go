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

// FreezeByteStrings transfers a byte allocation to an immutable string
// when the ordered statements release the source immediately afterwards.
// The drop audits have already excluded later uses, including aliases.
// Leave the guarded release in place. The runtime clears the allocation
// record only if the string covers the entire allocation.
func FreezeByteStrings(fn *ir.Func) {
	if fn.HasDefer() {
		return
	}
	scan := func(list *ir.Nodes) {
		for body := *list; len(body) >= 2; body = body[1:] {
			as, ok := body[0].(*ir.AssignStmt)
			if !ok || !as.Def || len(as.Init()) != 0 {
				continue
			}
			conv, ok := as.Y.(*ir.ConvExpr)
			if !ok || conv.Op() != ir.OBYTES2STR || conv.Type() != types.Types[types.TSTRING] ||
				len(conv.Init()) != 0 || !ir.StringSnapshotSource(conv) {
				continue
			}
			slot, ok := as.X.(*ir.Name)
			if !ok || slot.Class != ir.PAUTO || slot.Curfn != fn || slot.Addrtaken() || slot.Esc() == ir.EscHeap {
				continue
			}
			info := typecheck.Target.OwnershipStringSnapshots[conv]
			record := info.Storage
			if info.Source == nil || conv.X != info.Source || record == nil || record.Curfn != fn || record.Esc() == ir.EscHeap {
				continue
			}
			if sliceRelease(body[1]) != record && !freezesResult(fn, body[1:], slot, record) {
				continue
			}
			target := typecheck.LookupRuntime("ownershipTakeString", record.Type())
			as.Y = typecheck.Call(conv.Pos(), target, ir.Nodes{conv.X, typecheck.NodAddr(record)}, false)
			if base.Flag.LowerM > 1 {
				base.WarnfAt(conv.Pos(), "ownership: string can take a complete byte allocation")
			}
		}
	}
	ir.Visit(fn, func(n ir.Node) { statementLists(n, scan) })
}

// In a return the only intervening operation may be a copy of the
// new header into the temporary delivered to the caller.
func freezesResult(fn *ir.Func, tail ir.Nodes, slot, record *ir.Name) bool {
	if len(tail) < 3 || !ownsString(fn) || sliceRelease(tail[1]) != record {
		return false
	}
	save, ok := tail[0].(*ir.AssignStmt)
	if !ok || save.Y != slot || len(save.Init()) != 0 {
		return false
	}
	tmp, ok := save.X.(*ir.Name)
	ret, returning := tail[2].(*ir.ReturnStmt)
	return ok && tmp.AutoTemp() && !tmp.Addrtaken() && tmp.Curfn == fn &&
		returning && len(ret.Init()) == 0 && len(ret.Results) == 1 && ret.Results[0] == tmp
}
