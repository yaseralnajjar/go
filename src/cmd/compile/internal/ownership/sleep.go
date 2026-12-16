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

func sleepFunction(fn *ir.Func) bool {
	return fn != nil && fn.Sym().Pkg.Path == "time" && fn.Sym().Name == "Sleep"
}

func sleepSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() != nil || sig.HasShape() || sig.IsVariadic() || sig.NumParams() != 1 || sig.NumResults() != 0 {
		return false
	}
	t := sig.Param(0).Type
	return t.IsKind(types.TINT64) && t.Sym() != nil && t.Sym().Pkg == fn.Sym().Pkg && t.Sym().Name == "Duration"
}

// A direct-entry program has no other goroutines to dispatch. The
// linker excludes this blocking wrapper from scheduled programs.
func installSleep(fn *ir.Func) {
	if !base.Flag.Std || !sleepFunction(fn) || fn.Sym().Pkg != types.LocalPkg || fn.Sym().Linkname != "" || len(fn.Body) != 0 || fn.Pragma != ir.Noescape || !sleepSignature(fn) {
		reject(fn, "invalid time.Sleep declaration")
		return
	}
	d, _ := fn.Type().Param(0).Nname.(*ir.Name)
	if d == nil || ir.IsBlank(d) || d.Curfn != fn || d.Class != ir.PPARAM {
		reject(fn, "missing time.Sleep duration")
		return
	}
	ir.WithFunc(fn, func() {
		fn.Pragma = ir.Nosplit | ir.Noinline
		ns := typecheck.Conv(d, types.Types[types.TINT64])
		fn.Body = ir.Nodes{typecheck.Call(fn.Pos(), typecheck.LookupRuntime("ownershipDelay"), ir.Nodes{ns}, false)}
	})
}

// A scheduler entry consumes cancellation. A checked helper passes
// it on. The duration is evaluated once before parking.
func (c *checker) sleep(call *ir.CallExpr, fn *ir.Func) ir.Node {
	if !sleepSignature(fn) || fn.Sym().Linkname != "" || len(call.Args) != 1 || len(call.Init()) != 0 || call.GoDefer || call.IsDDD || !types.Identical(call.Args[0].Type(), fn.Type().Param(0).Type) {
		reject(call, "time.Sleep requires a direct call with one duration")
		return call
	}
	if len(c.workers.sites) == 0 && !handoffWorker(c.fn) && !typecheck.Target.OwnershipCancel[c.fn] {
		return call
	}
	ns := typecheck.Conv(call.Args[0], types.Types[types.TINT64])
	return c.cancelGuard(typecheck.Call(call.Pos(), typecheck.LookupRuntime("ownershipSleep"), ir.Nodes{ns}, false))
}
