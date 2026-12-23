// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// LaunchTemplate reports whether a typed body needs the consumer's
// launch graph. The signature is disjoint from receiver, callback,
// projection and factory templates. There is no callable summary.
func LaunchTemplate(pkg *ir.Package, fn *ir.Func) bool {
	return pkg.OwnershipTemplates[fn] && launchSignature(fn)
}

func launchSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if !types.IsExported(fn.Sym().Name) || fn.Sym().Linkname != "" || fn.Pragma != 0 || ir.IsIntrinsicSym(fn.Sym()) ||
		sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() || sig.NumResults() > 1 {
		return false
	}
	if sig.NumResults() == 1 && (sig.Result(0).Sym != nil || !scalar(sig.Result(0).Type)) {
		return false
	}
	for _, p := range sig.Params() {
		if !scalar(p.Type) && !p.Type.IsChan() {
			return false
		}
	}
	return true
}

// Retain the source after selecting its transitive dependencies. An
// intermediate package may forward another launch body. It must never
// issue a call or a proof for a function that still needs expansion.
func exportLaunchers(pkg *ir.Package) {
	if base.Ctxt.Pkgpath == "main" || base.Flag.Cfg.OwnershipRoots == nil {
		return
	}
	ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
		for _, fn := range group {
			if !concreteBody(fn) || !ir.Any(fn, func(n ir.Node) bool {
				return n.Op() == ir.OGO || LaunchTemplate(pkg, directTarget(n))
			}) {
				continue
			}
			if recursive || !launchSignature(fn) || !frameParameters(fn) || ir.Any(fn, func(n ir.Node) bool {
				switch n.Op() {
				case ir.OCLOSURE, ir.ODEFER, ir.ORECOVER, ir.OGOTO, ir.OLABEL:
					return true
				}
				x, ok := n.(*ir.Name)
				return ok && (x.Class == ir.PEXTERN || x.Class == ir.PFUNC && x.Type().HasShape())
			}) {
				reject(fn, "dependency launch requires an exported, nonrecursive function with stable channels, scalar values and local control flow")
				continue
			}
			markTemplate(pkg, fn)
		}
	})
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		if !LaunchTemplate(pkg, fn) {
			return false
		}
		fn.Body = nil
		return true
	})
}

// Give each imported declaration a single local node for call graph
// analysis. Replaying a caller must resolve its edges to the same nodes.
// Do not rewrite indirect or conditional uses. verifyTemplates rejects
// any remaining reference to a body without a callable implementation.
type launchImports struct {
	local  map[*ir.Func]*ir.Func
	source map[*ir.Func]*ir.Func
}

func importLaunchers(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) launchImports {
	var imports launchImports
	if len(pkg.OwnershipTemplates) == 0 {
		return imports
	}
	for i := 0; i < len(pkg.Funcs); i++ {
		for _, stmt := range pkg.Funcs[i].Body {
			call, _ := launcherCall(stmt)
			if call == nil {
				continue
			}
			target := directTarget(call)
			if !LaunchTemplate(pkg, target) {
				continue
			}
			fn := imports.local[target]
			if fn == nil {
				fn = readFrame(pkg, target, read)
				if fn == nil || !concreteBody(fn) {
					reject(call, "missing self-contained launch body")
					return imports
				}
				if imports.local == nil {
					imports.local = make(map[*ir.Func]*ir.Func)
					imports.source = make(map[*ir.Func]*ir.Func)
				}
				imports.local[target] = fn
				imports.source[fn] = target
				pkg.Funcs = append(pkg.Funcs, fn)
			}
			call.Fun = fn.Nname
		}
	}
	return imports
}

// The package that defines a worker or a synchronous helper may be a
// transitive import of main. Remember the original edge, never grant
// permission to all symbols in that package.
func recordLaunchCalls(pkg *ir.Package, fn *ir.Func) {
	ir.Visit(fn, func(n ir.Node) {
		target := directTarget(n)
		if target == nil || target.Sym().Pkg == types.LocalPkg || pkg.OwnershipTemplates[target] {
			return
		}
		if pkg.OwnershipLaunchCalls == nil {
			pkg.OwnershipLaunchCalls = make(map[*ir.CallExpr]*ir.Func)
		}
		pkg.OwnershipLaunchCalls[n.(*ir.CallExpr)] = target
	})
}

func replayedLaunchCall(pkg *ir.Package, call *ir.CallExpr, target *ir.Func) bool {
	if target == nil || pkg.OwnershipLaunchCalls[call] != target {
		return false
	}
	_, checked := pkg.OwnershipSummaries[target]
	return checked
}
