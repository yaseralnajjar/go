// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"strings"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// The back end replaces each direct call with an SSA operation.
// No assembly or fallback body is linked. Verify the signature
// before certifying the address as a synchronous non-retaining borrow.
func checkAtomic(pkg *ir.Package, fn *ir.Func) {
	if !base.Flag.Std || fn.Sym().Pkg != types.LocalPkg || fn.Sym().Linkname != "" || len(fn.Body) != 0 ||
		fn.Pragma != ir.Noescape || !ir.IsIntrinsicSym(fn.Sym()) || !atomicSignature(fn.Sym().Name, fn.Type()) {
		reject(fn, "expected a compiler intrinsic with an integer atomic signature")
		return
	}
	markIntrinsic(pkg, fn)
	readOnly := []byte{0}
	if strings.HasPrefix(fn.Sym().Name, "Load") {
		readOnly[0] = 1
	}
	saveSummary(pkg, fn, ir.OwnershipSummary{ReadOnly: readOnly})
}

func atomicSignature(name string, sig *types.Type) bool {
	if sig.Recv() != nil || sig.NumParams() == 0 || sig.IsVariadic() || sig.HasShape() {
		return false
	}
	addr := sig.Param(0).Type
	if !addr.IsPtr() || addr.Sym() != nil {
		return false
	}
	t := addr.Elem()
	var suffix string
	switch t {
	case types.Types[types.TINT32]:
		suffix = "Int32"
	case types.Types[types.TINT64]:
		suffix = "Int64"
	case types.Types[types.TUINT32]:
		suffix = "Uint32"
	case types.Types[types.TUINT64]:
		suffix = "Uint64"
	case types.Types[types.TUINTPTR]:
		suffix = "Uintptr"
	default:
		return false
	}
	op, ok := strings.CutSuffix(name, suffix)
	if !ok {
		return false
	}
	for _, f := range sig.Params()[1:] {
		if f.Type != t {
			return false
		}
	}
	args, result := 2, t
	switch op {
	case "Store":
		return sig.NumParams() == 2 && sig.NumResults() == 0
	case "Load":
		args = 1
	case "CompareAndSwap":
		args, result = 3, types.Types[types.TBOOL]
	case "Add", "Swap", "And", "Or":
	default:
		return false
	}
	return sig.NumParams() == args && sig.NumResults() == 1 && sig.Result(0).Type == result
}

// Taking the address of a private integer excludes ordinary access.
// Its only legal use is as the storage operand of a direct atomic
// intrinsic. In particular a local copy of its address is forbidden.
func atomicGlobal(x *ir.Name) bool {
	return x.Class == ir.PEXTERN && x.Addrtaken() && x.Sym().Pkg == types.LocalPkg &&
		x.Sym().Linkname == "" && !types.IsExported(x.Sym().Name) && x.Type().IsInteger()
}

func atomicAddress(call *ir.CallExpr, a ir.Node) *ir.Name {
	addr, ok := a.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 || len(call.Args) == 0 || call.Args[0] != a || call.GoDefer {
		return nil
	}
	x, ok := addr.X.(*ir.Name)
	if !ok || !atomicGlobal(x) {
		return nil
	}
	fn := directTarget(call)
	if fn == nil || fn.Sym().Pkg == nil || fn.Sym().Pkg.Path != "sync/atomic" || fn.Sym().Linkname != "" ||
		!ir.IsIntrinsicSym(fn.Sym()) || !atomicSignature(fn.Sym().Name, fn.Type()) ||
		!types.Identical(fn.Type().Param(0).Type, addr.Type()) {
		return nil
	}
	return x
}

// UsesPackageState rechecks global scalar and record accesses after lowering.
// Workers may read published values, use direct atomic operands and
// access values protected by a verified mutex. The linker
// propagates ordinary state access through the entire worker call graph.
func UsesPackageState(fn *ir.Func) bool {
	private := false
	_, guarded := typecheck.Target.OwnershipLockHelpers[fn]
	guards := typecheck.Target.OwnershipGuards
	ranks := typecheck.Target.OwnershipLockRanks
	loans := collectTableLoans(fn)
	published := typecheck.Target.OwnershipPublished
	verify := len(published) != 0 && !slices.Contains(typecheck.Target.Inits, fn)
	var globals packageReads
	var reads presenceReads
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		parent, grand, outer := w.parent, w.grand, w.outer
		packageWrites(n, func(x *ir.Name) {
			if cpuStorage(x) {
				reject(n, "CPU feature storage is read-only")
			}
			if staticRecord(x) && (n != x.Defn || !fn.IsPackageInit()) {
				reject(n, "cannot replace or take the address of a static record binding")
			}
			if verify && published[x] {
				reject(n, "write or alias of published package value")
			}
			globals.access(x, true)
		})
		if x, ok := n.(*ir.Name); ok {
			if x.Class == ir.PEXTERN && (guards[x] != nil || len(ranks) != 0 && mutexType(x.Type())) {
				guarded = true
			}
			if x.Op() == ir.ONAME && reads.checkRowUse(fn, x, &w) {
				return false
			}
			if x.Op() == ir.ONAME && scalarTable(x) {
				if !scalarTableUse(fn, x, parent, grand, outer, true) {
					reject(x, "package table requires a read-only access")
				}
				return false
			}
			if x.Op() == ir.ONAME && loans.check(x) {
				if !loans.use(fn, x, parent, grand, true) {
					reject(n, "package string table requires a read-only access")
				}
			} else if x.Op() == ir.ONAME && x.Class == ir.PEXTERN {
				switch {
				case cpuStorage(x):
					if !cpuFeature(x) && !cpuFeature(parent) {
						reject(x, "expected a read of a published CPU feature")
					}
				case staticRecord(x):
					private = true
					globals.access(x, false)
				case published[x] && packageValue(x):
					return false
				case atomicGlobal(x):
					if call, ok := grand.(*ir.CallExpr); !ok || atomicAddress(call, parent) != x {
						reject(n, "package atomic requires a direct integer atomic operation")
					}
				case scalar(x.Type()), packageAggregate(x):
					if !guardableValue(x) || guards[x] == nil {
						private = true
						globals.access(x, false)
					}
				}
			}
			return false
		}
		return w.children(n)
	}
	for _, n := range fn.Body {
		w.visit(n)
	}
	reads.verify(fn, nil)
	if !verifyCellIndices(typecheck.Target, fn) {
		reject(fn, "cannot verify saved shared array index after lowering")
	}
	if guarded && !slices.Contains(typecheck.Target.Inits, fn) && !verifyMutexes(fn, guards, ranks) {
		reject(fn, "cannot verify mutex protection after lowering")
	}
	globals.emit(fn)
	return private
}
