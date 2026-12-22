// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A private tail call can finish building a slice in the caller's
// frame. The caller has no continuation that could observe a change
// to the local header. Keep the original allocation, all growth and
// every exit in one graph for the ordinary move and cleanup checks.
func joinSliceTails(pkg *ir.Package) {
	candidates := make(map[*ir.Func]*ir.CallExpr)
	for _, caller := range pkg.Funcs {
		if !concreteBody(caller) || !validOwnedSliceSignature(caller, ir.OwnershipSummary{}, false) || caller.Type().NumResults() != 1 {
			continue
		}
		ret, ok := caller.Body[len(caller.Body)-1].(*ir.ReturnStmt)
		if !ok || len(ret.Results) != 1 || len(ret.Init()) != 0 {
			continue
		}
		target := directTarget(ret.Results[0])
		if target == nil || target == caller || !concreteBody(target) || target.Pragma != 0 || types.IsExported(target.Sym().Name) ||
			pkg.OwnershipTemplates[target] || pkg.OwnershipMethodOrigins[target] != nil || target.Nname.Addrtaken() || !validOwnedSliceSignature(target, ir.OwnershipSummary{}, false) || target.Type().NumResults() != 1 ||
			!types.IdenticalStrict(caller.Type().Result(0).Type, target.Type().Result(0).Type) {
			continue
		}
		candidates[caller] = ret.Results[0].(*ir.CallExpr)
	}
	if len(candidates) == 0 {
		return
	}

	refs := functionReferences(pkg)
	moved := make(map[*ir.Func]bool)
	ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, caller := range group {
			call := candidates[caller]
			if call == nil {
				continue
			}
			target := directTarget(call)
			if refs[target] != 1 || moved[target] || !tailFrame(caller) || !tailFrame(target) {
				continue
			}
			bindings := tailBindings(caller, target, call)
			if bindings == nil {
				continue
			}
			ir.WithFunc(caller, func() {
				for _, x := range target.Dcl {
					if x.Class == ir.PAUTO {
						x.Curfn = caller
						caller.Dcl = append(caller.Dcl, x)
					}
				}
				body := bindFrame(caller, target, call, target.Body, bindings)
				caller.Body = append(caller.Body[:len(caller.Body)-1], body...)
			})
			moved[target] = true
		}
	})
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool { return moved[fn] })
}

// A different frame must not change a deferred action, a recovery
// boundary, or a reference to a captured variable.
func tailFrame(fn *ir.Func) bool {
	if fn.RangeParent != nil || fn.Sym().Linkname != "" || ir.IsIntrinsicSym(fn.Sym()) {
		return false
	}
	for _, x := range fn.Dcl {
		if x.Curfn != fn || x.IsClosureVar() {
			return false
		}
	}
	return !ir.Any(fn, func(n ir.Node) bool {
		switch n.Op() {
		case ir.ODEFER, ir.OGO, ir.OCLOSURE, ir.OGOTO, ir.OLABEL, ir.ORECOVER:
			return true
		}
		return false
	})
}

// Give scalar operands their own slots, in argument order. Substitute
// slice headers only for distinct unaliased names. An incoming borrow
// must stay immutable. Only a local can supply a growing accumulator.
func tailBindings(caller, target *ir.Func, call *ir.CallExpr) map[*ir.Name]*ir.Name {
	if len(call.Init()) != 0 || len(call.Fun.Init()) != 0 || call.GoDefer || call.IsDDD || call.RType != nil || call.DeferAt != nil || len(call.KeepAlive) != 0 || len(call.Args) != target.Type().NumParams() {
		return nil
	}
	args := make(map[*ir.Name]*ir.Name)
	var seen ir.NameSet
	reassigned := indexOracle(target)
	grows := false
	for j, arg := range call.Args {
		f := target.Type().Param(j)
		p, ok := f.Nname.(*ir.Name)
		if !ok || p.Class != ir.PPARAM || p.Addrtaken() || p.IsClosureVar() || ir.IsBlank(p) || !types.IdenticalStrict(f.Type, arg.Type()) {
			return nil
		}
		if scalar(f.Type) {
			continue
		}
		x, ok := arg.(*ir.Name)
		if !ok || !fixedSlice(f.Type) || !sourceName(caller, x) || x.Addrtaken() || seen.Has(x) || x.Class != ir.PAUTO && x.Class != ir.PPARAM {
			return nil
		}
		if reassigned().Reassigned(p) {
			if x.Class != ir.PAUTO || !ir.Any(target, func(n ir.Node) bool {
				as, ok := n.(*ir.AssignStmt)
				return ok && selfAppend(as, p)
			}) {
				return nil
			}
			grows = true
		}
		seen.Add(x)
		args[p] = x
	}
	if !grows {
		return nil
	}
	return args
}
