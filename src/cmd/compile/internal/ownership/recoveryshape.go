// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A shape body can normally be emitted by multiple importers. Only
// package main has no importer, so its own instantiations have one
// producer for both the handler signature and private failure result.
func localShape(fn *ir.Func) bool {
	sig := fn.Type()
	if !sig.HasShape() || base.Ctxt.Pkgpath != "main" || fn.Sym().Pkg != types.LocalPkg ||
		!fn.Dupok() || fn.OClosure != nil || fn.Wrapper() || len(fn.Body) == 0 || sig.Recv() != nil || sig.NumParams() == 0 {
		return false
	}
	dict := sig.Param(0)
	return dict.Sym != nil && dict.Sym.Name == typecheck.LocalDictName && dict.Nname != nil && dict.Type.IsPtr()
}

// Direct generic calls invoke the shape with a dictionary. The reader
// also emits a concrete wrapper for uses as a function value, even if
// none exist. An unused wrapper must not introduce an unprotected
// caller. The handler can live several calls above the shape. Omit it
// before planning failure edges only when the entire package has no
// reference, including hidden operands. Keep every addressable wrapper.
func discardUnusedRecoveryWrappers(pkg *ir.Package, handlers recoverySites) {
	if base.Ctxt.Pkgpath != "main" || len(handlers.entries) == 0 {
		return
	}
	discardUnusedWrappers(pkg, func(fn *ir.Func) bool {
		if fn.Sym().Pkg != types.LocalPkg || types.IsExported(fn.Sym().Name) {
			return false
		}
		// The reader emits a bare call, a return or a sequence of
		// assignments depending on the result count. Only the edge
		// to the private shape matters for an unreferenced wrapper.
		return ir.Any(fn, func(n ir.Node) bool {
			target := directTarget(n)
			return target != nil && target.Type().NumResults() == fn.Type().NumResults() && localShape(target) && privateHelper(target)
		})
	})
}

// A generated wrapper for a generic function can disappear only when
// no reference to it survives, including hidden operands.
func discardUnusedWrappers(pkg *ir.Package, candidate func(*ir.Func) bool) {
	discardUnreferenced(pkg, func(fn *ir.Func) bool {
		return fn.Wrapper() && fn.Dupok() && candidate(fn)
	})
}

// Only private, ordinary function declarations can be candidates.
// Start at every other body and follow all references, including hidden
// operands and function values. A chain or cycle of unused helpers cannot
// make itself reachable. Each body enters the worklist at most once.
func discardUnreferenced(pkg *ir.Package, candidate func(*ir.Func) bool) {
	var unused map[*ir.Func]bool
	for _, fn := range pkg.Funcs {
		if fn.IsPackageInit() || fn.Sym().Linkname != "" || fn.Nname.Addrtaken() || fn.Type().Recv() != nil || !candidate(fn) {
			continue
		}
		if unused == nil {
			unused = make(map[*ir.Func]bool)
		}
		unused[fn] = true
	}
	if len(unused) == 0 {
		return
	}
	var work []*ir.Func
	for _, fn := range pkg.Funcs {
		if !unused[fn] {
			work = append(work, fn)
		}
	}
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC && unused[x.Func] {
			delete(unused, x.Func)
			work = append(work, x.Func)
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for len(work) > 0 && len(unused) > 0 {
		fn := work[len(work)-1]
		work = work[:len(work)-1]
		visit(fn)
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool { return unused[fn] })
}
