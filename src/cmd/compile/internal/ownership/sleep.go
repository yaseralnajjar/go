// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/objabi"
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
	return durationType(sig.Param(0).Type, fn.Sym().Pkg)
}

func durationType(t *types.Type, pkg *types.Pkg) bool {
	return t.IsKind(types.TINT64) && t.Sym() != nil && t.Sym().Pkg == pkg && t.Sym().Name == "Duration"
}

// TimeOperation reports which declarations in the checked time package
// must be implemented by the compiler.
func TimeOperation(name string) bool {
	return name == "Sleep" || name == "After" || name == "NewTimer" || name == "AfterFunc" || clockOperation(name) != ""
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

// The runtime clock rejects negative readings before returning its
// unsigned count, so the signed and unsigned APIs observe the same value.
func signedClock(fn *ir.Func) bool {
	return base.Flag.Std && base.Ctxt.Pkgpath == objabi.OwnershipClockPackage &&
		fn.Sym().Pkg == types.LocalPkg && fn.Sym().Name == "monoTime" && fn.Sym().Linkname == objabi.OwnershipClockSymbol
}

// Only substitute bodyless declarations controlled by the toolchain.
func installTimer(fn *ir.Func) {
	clock := clockOperation(fn.Sym().Name)
	valid := RequiresScheduler(fn) || timerMethod(fn)
	pragma := ir.Noescape
	// A callback may outlive registration. Its captures must pass the
	// worker checks before this operation can be lowered.
	if callbackTimer(fn) {
		pragma = 0
	}
	if clock != "" {
		valid = fn.Type().Recv() == nil && !fn.Type().HasShape() &&
			types.Identical(fn.Type(), typecheck.LookupRuntime(clock).Type())
	}
	signed := signedClock(fn)
	if signed {
		clock = "ownershipNow"
		pragma = 0
		sig := fn.Type()
		valid = sig.Recv() == nil && !sig.HasShape() && sig.NumParams() == 0 && sig.NumResults() == 1 && sig.Result(0).Type == types.Types[types.TINT64]
	}
	if !base.Flag.Std || fn.Sym().Pkg != types.LocalPkg || fn.Sym().Linkname != "" && !signed ||
		len(fn.Body) != 0 || fn.Pragma != pragma || !valid {
		reject(fn, "invalid "+base.Ctxt.Pkgpath+"."+fn.Sym().Name+" declaration")
		return
	}
	// Reading either clock cannot suspend or require a scheduler.
	if clock != "" {
		ir.WithFunc(fn, func() {
			fn.Pragma = ir.Nosplit | ir.Noinline
			var call ir.Node = typecheck.Call(fn.Pos(), typecheck.LookupRuntime(clock), nil, false)
			if signed {
				call = typecheck.Conv(call, types.Types[types.TINT64])
			}
			fn.Body = ir.Nodes{typecheck.Stmt(ir.NewReturnStmt(fn.Pos(), ir.Nodes{call}))}
		})
		return
	}
	// A fresh timer has no callable entry. Direct-entry programs use
	// a blocking Sleep wrapper that the linker excludes from scheduled code.
	if afterFunction(fn) || newTimerFunction(fn) || callbackTimer(fn) || timerMethod(fn) {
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
		args := relativeWait(d)
		fn.Body = ir.Nodes{typecheck.Call(fn.Pos(), typecheck.LookupRuntime("ownershipDelay"), args, false)}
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
	args := relativeWait(call.Args[0])
	return c.cancelGuard(typecheck.Call(call.Pos(), typecheck.LookupRuntime("ownershipSleep"), args, false))
}

func afterFunction(fn *ir.Func) bool {
	return fn != nil && fn.Sym().Pkg.Path == "time" && fn.Sym().Name == "After"
}

func afterSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if !durationParameter(fn) || sig.NumResults() != 1 {
		return false
	}
	return timerChannel(sig.Result(0).Type, fn.Sym().Pkg)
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
