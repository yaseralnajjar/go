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

// FreezeByteStrings recognizes the ordered tail of return string(b).
// The only intervening operations must save the result and release b.
// In particular a deferred write must still see a mutable, independent b.
// Leave the release in place. The runtime clears the allocation record
// only if it can transfer the entire allocation to the returned string.
func FreezeByteStrings(fn *ir.Func) {
	if !ownsString(fn) || fn.HasDefer() {
		return
	}
	for body := fn.Body; len(body) >= 4; body = body[1:] {
		as, ok := body[0].(*ir.AssignStmt)
		if !ok || !as.Def || len(as.Init()) != 0 {
			continue
		}
		conv, ok := as.Y.(*ir.ConvExpr)
		if !ok || conv.Op() != ir.OBYTES2STR || conv.Type() != types.Types[types.TSTRING] || len(conv.Init()) != 0 {
			continue
		}
		info := typecheck.Target.OwnershipStringSnapshots[conv]
		record := info.Storage
		if info.Source == nil || conv.X != info.Source || record == nil ||
			record.Curfn != fn || record.Esc() == ir.EscHeap || sliceRelease(body[2]) != record {
			continue
		}
		save, ok := body[1].(*ir.AssignStmt)
		slot, local := as.X.(*ir.Name)
		if !ok || !local || slot.Class != ir.PAUTO || slot.Curfn != fn || slot.Addrtaken() || slot.Esc() == ir.EscHeap ||
			save.Y != slot || len(save.Init()) != 0 {
			continue
		}
		tmp, ok := save.X.(*ir.Name)
		ret, returning := body[3].(*ir.ReturnStmt)
		if !ok || !tmp.AutoTemp() || tmp.Addrtaken() || tmp.Curfn != fn ||
			!returning || len(ret.Init()) != 0 || len(ret.Results) != 1 || ret.Results[0] != tmp {
			continue
		}
		target := typecheck.LookupRuntime("ownershipTakeString", record.Type())
		as.Y = typecheck.Call(conv.Pos(), target, ir.Nodes{conv.X, typecheck.NodAddr(record)}, false)
		if base.Flag.LowerM > 1 {
			base.WarnfAt(conv.Pos(), "ownership: return string can take a complete byte allocation")
		}
	}
}
