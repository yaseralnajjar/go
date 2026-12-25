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

// PollOperation identifies the scalar-only scheduler interface of the
// checked internal/poll package. Descriptor ownership stays in Go.
func PollOperation(name string) string {
	switch name {
	case "pollTicket":
		return "ownershipPollTicket"
	case "pollWait":
		return "ownershipPollWait"
	case "pollNotify":
		return "ownershipPollNotify"
	}
	return ""
}

func installPollOperation(fn *ir.Func, op string) {
	target := typecheck.LookupRuntime(op)
	sig := fn.Type()
	if !base.Flag.Std || fn.Sym().Pkg != types.LocalPkg || fn.Sym().Linkname != "" || len(fn.Body) != 0 ||
		fn.Pragma != ir.Noescape || sig.Recv() != nil || sig.HasShape() || !types.IdenticalStrict(sig, target.Type()) {
		reject(fn, "invalid internal/poll operation")
		return
	}
	var args ir.Nodes
	for _, param := range sig.Params() {
		x, ok := param.Nname.(*ir.Name)
		if !ok || x.Class != ir.PPARAM || x.Curfn != fn || ir.IsBlank(x) {
			reject(fn, "missing poll operation argument")
			return
		}
		args.Append(x)
	}
	ir.WithFunc(fn, func() {
		fn.Pragma = ir.Nosplit | ir.Noinline
		call := typecheck.Call(fn.Pos(), target, args, false)
		if sig.NumResults() == 0 {
			fn.Body = ir.Nodes{call}
		} else {
			fn.Body = ir.Nodes{typecheck.Stmt(ir.NewReturnStmt(fn.Pos(), ir.Nodes{call}))}
		}
	})
}

// A poll wait always transfers control to the scheduler before
// returning to a worker, including on invalid input or a stale ticket.
// Notifications and ticket reads do not carry this guarantee.
func pollWaitCall(call *ir.CallExpr) bool {
	fn := staticTarget(call)
	return fn != nil && fn.Sym().Pkg.Path == "internal/poll" && fn.Sym().Name == "pollWait"
}
