// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Each package can emit its own copy of an instantiated function.
// Direct calls and a materialized dictionary parameter are required
// before giving that copy a private recovery convention.
func recoveryShape(fn *ir.Func) bool {
	return shapeBody(fn) && !fn.Nname.Addrtaken() && fn.Type().Param(0).Nname != nil
}

// Failure results, lifted handlers and proven argument requirements
// depend on the callers in this package. Such entries must not coalesce
// with the same instantiation in another package.
// Bind the verified names after analysis, so checking still sees each
// original declaration and its dependencies.
func (signals unwindPlan) bindPrivateShapes(pkg *ir.Package, handlers recoverySites) {
	for i, fn := range pkg.Funcs {
		parent := fn.ClosureParent
		handler := handlers.entries[fn] && parent != nil && parent.Type().HasShape()
		var name string
		switch {
		case handler || fn.Type().HasShape() && signals[fn] != nil:
			name = ".ownershipUnwind"
		case fn.Type().HasShape() && pkg.OwnershipSummaries[fn].MinLength != 0:
			name = ".ownershipPrefix"
		default:
			continue
		}
		if fn.LSym != nil || fn.Sym().Linkname != "" || fn.Nname.Addrtaken() || !fn.Dupok() {
			reject(fn, "generic contract requires a private checked entry")
			continue
		}
		sym := types.LocalPkg.LookupNum(name, i)
		sym.SetFunc(true)
		fn.Nname.SetSym(sym)
		fn.SetDupok(false)
	}
}

// Direct generic calls invoke the shape with a dictionary. The reader
// also emits a concrete wrapper for uses as a function value, even if
// none exist. An unused wrapper must not introduce an unprotected
// caller. The handler can live in an importing package. Omit it
// before planning failure edges only when the entire package has no
// reference, including hidden operands. Keep every addressable wrapper.
func discardUnusedRecoveryWrappers(pkg *ir.Package) {
	discardUnusedWrappers(pkg, func(fn *ir.Func) bool {
		// The reader emits a bare call, a return or a sequence of
		// assignments depending on the result count. Only the edge
		// to the private shape matters for an unreferenced wrapper.
		return ir.Any(fn, func(n ir.Node) bool {
			target := directTarget(n)
			if target == nil || target.Type().NumResults() != fn.Type().NumResults() || !recoveryShape(target) {
				return false
			}
			// Allocation proofs are inferred after wrapper pruning.
			return privateHelper(target) || ownedSliceSignature(target)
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
	retain := func(fn *ir.Func) {
		if unused[fn] {
			delete(unused, fn)
			work = append(work, fn)
		}
	}
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.Name:
			if n.Class == ir.PFUNC {
				retain(n.Func)
			}
		case *ir.CallExpr:
			// A pending optional method is an edge only while its
			// interface call is reachable. Once rewritten, the direct
			// target is visible in the call itself.
			if n.Op() == ir.OCALLINTER {
				retain(pkg.OwnershipMethodCalls[n])
			}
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
