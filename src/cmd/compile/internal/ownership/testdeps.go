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

// Only the standard test harness may declare these two operations. Neither
// operation can expose a pointer into the initial process stack.
func installTestOperation(fn *ir.Func) {
	sig := fn.Type()
	if !base.Flag.Std || fn.Sym().Pkg != types.LocalPkg || fn.Sym().Linkname != "" || len(fn.Body) != 0 || fn.Pragma != ir.Noescape ||
		sig.Recv() != nil || sig.NumParams() != 0 || sig.HasShape() || sig.IsVariadic() {
		reject(fn, "invalid test operation")
		return
	}
	ir.WithFunc(fn, func() {
		fn.Pragma = ir.Nosplit | ir.Noinline
		pos := fn.Pos()
		switch {
		case fn.Sym().Name == "HasArgs" && sig.NumResults() == 1 && sig.Result(0).Type == types.Types[types.TBOOL]:
			call := typecheck.Call(pos, typecheck.LookupRuntime("ownershipTestArgs"), nil, false)
			fn.Body = ir.Nodes{typecheck.Stmt(ir.NewReturnStmt(pos, ir.Nodes{call}))}
		case fn.Sym().Name == "Fail" && sig.NumResults() == 0:
			fn.Body = ir.Nodes{typecheck.Call(pos, typecheck.LookupRuntime("ownershipTestFail"), nil, false)}
		default:
			reject(fn, "invalid test operation signature")
		}
	})
}
