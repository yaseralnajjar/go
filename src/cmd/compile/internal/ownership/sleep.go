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
	return durationParameter(fn) && fn.Type().NumResults() == 0
}

func durationParameter(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() != nil || sig.HasShape() || sig.IsVariadic() || sig.NumParams() != 1 {
		return false
	}
	t := sig.Param(0).Type
	return t.IsKind(types.TINT64) && t.Sym() != nil && t.Sym().Pkg == fn.Sym().Pkg && t.Sym().Name == "Duration"
}

// TimeOperation reports which declarations in the checked time package
// must be implemented by the compiler.
func TimeOperation(name string) bool {
	return name == "Sleep" || name == "After" || clockOperation(name) != ""
}

func clockOperation(name string) string {
	switch name {
	case "readTime":
		return "ownershipReadTime"
	case "readMonotonic":
		return "ownershipNow"
	}
	return ""
}

// Only substitute bodyless declarations controlled by the toolchain.
func installTimer(fn *ir.Func) {
	clock := clockOperation(fn.Sym().Name)
	valid := RequiresScheduler(fn)
	if clock != "" {
		valid = fn.Type().Recv() == nil && !fn.Type().HasShape() &&
			types.Identical(fn.Type(), typecheck.LookupRuntime(clock).Type())
	}
	if !base.Flag.Std || fn.Sym().Pkg != types.LocalPkg || fn.Sym().Linkname != "" ||
		len(fn.Body) != 0 || fn.Pragma != ir.Noescape || !valid {
		reject(fn, "invalid time."+fn.Sym().Name+" declaration")
		return
	}
	// Reading either clock cannot suspend or require a scheduler.
	if clock != "" {
		ir.WithFunc(fn, func() {
			fn.Pragma = ir.Nosplit | ir.Noinline
			call := typecheck.Call(fn.Pos(), typecheck.LookupRuntime(clock), nil, false)
			fn.Body = ir.Nodes{typecheck.Stmt(ir.NewReturnStmt(fn.Pos(), ir.Nodes{call}))}
		})
		return
	}
	// A fresh timer has no callable entry. Direct-entry programs use
	// a blocking Sleep wrapper that the linker excludes from scheduled code.
	if afterFunction(fn) {
		markIntrinsic(typecheck.Target, fn)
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
	if !c.canSuspend() {
		return call
	}
	ns := typecheck.Conv(call.Args[0], types.Types[types.TINT64])
	return c.cancelGuard(typecheck.Call(call.Pos(), typecheck.LookupRuntime("ownershipSleep"), ir.Nodes{ns}, false))
}

func afterFunction(fn *ir.Func) bool {
	return fn != nil && fn.Sym().Pkg.Path == "time" && fn.Sym().Name == "After"
}

func afterSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if !durationParameter(fn) || sig.NumResults() != 1 {
		return false
	}
	ch := sig.Result(0).Type
	return ch.IsChan() && ch.ChanDir() == types.Crecv && ch.Elem().IsStruct() &&
		ch.Elem().Sym() != nil && ch.Elem().Sym().Pkg == fn.Sym().Pkg && ch.Elem().Sym().Name == "Time"
}

// A fresh timer consumed by one receive has no observable channel
// identity or losing readers. Its deadline can stay in the receiving
// frame. Never materialize an unchecked channel or an invented timestamp.
func afterReceive(n ir.Node) *ir.CallExpr {
	recv, ok := n.(*ir.UnaryExpr)
	if !ok || recv.Op() != ir.ORECV || len(recv.Init()) != 0 {
		return nil
	}
	call, ok := recv.X.(*ir.CallExpr)
	if !ok {
		return nil
	}
	fn := directTarget(call)
	if !afterFunction(fn) || !afterSignature(fn) || fn.Sym().Linkname != "" ||
		len(call.Args) != 1 || len(call.Init()) != 0 || call.GoDefer || call.IsDDD ||
		!types.Identical(call.Args[0].Type(), fn.Type().Param(0).Type) {
		return nil
	}
	return call
}
