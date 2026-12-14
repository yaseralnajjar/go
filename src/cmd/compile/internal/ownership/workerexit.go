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
	"cmd/internal/goobj"
)

// Each site is an entire statement. A direct call to runtime.Goexit
// terminates this frame. A helper needs a test before the next statement.
type exitSite struct {
	caller *ir.Func
	parent ir.Node
	call   *ir.CallExpr
}

type exitUses struct {
	launch bool
	other  bool
	calls  []exitSite
}

// Goexit runs defers without starting a panic. An ordinary return suffices
// at a goroutine entry, but not in a helper whose caller could continue.
// Walk back from every exit to prove that all paths end at a launch.
// Only private resultless helpers can carry the additional result.
func lowerWorkerExits(pkg *ir.Package, runtimePkg *types.Pkg) bool {
	if base.Ctxt.Pkgpath != "main" {
		return false
	}
	uses := make(map[*ir.Func]*exitUses)
	var exits []exitSite
	for _, fn := range pkg.Funcs {
		var invalid func(ir.Node, ir.Node, ir.Node) bool
		invalid = func(n, parent, outer ir.Node) bool {
			name, ok := n.(*ir.Name)
			if !ok {
				return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return invalid(child, n, parent) })
			}
			isRuntime := name.Sym() != nil && name.Sym().Pkg == runtimePkg
			if name.Class != ir.PFUNC || name.Func == nil {
				return isRuntime && (name.Class == ir.PEXTERN || name.Class == ir.PFUNC)
			}
			call, _ := parent.(*ir.CallExpr)
			direct := call != nil && call.Fun == name && directTarget(call) == name.Func
			immediate := direct && !call.GoDefer && len(call.Init()) == 0
			if isRuntime {
				if !immediate || len(call.Args) != 0 || !runtimeExit(name) || name.Sym().Linkname != "" {
					return true
				}
				exits = append(exits, exitSite{fn, outer, call})
				return false
			}
			if name.Sym().Pkg != types.LocalPkg || name.Func.Type().NumResults() != 0 {
				return false
			}
			u := uses[name.Func]
			if u == nil {
				u = new(exitUses)
				uses[name.Func] = u
			}
			if d, ok := outer.(*ir.GoDeferStmt); ok && direct && d.Op() == ir.OGO && d.Call == call && fn.Sym().Name == "main" {
				u.launch = true
			} else if immediate {
				u.calls = append(u.calls, exitSite{fn, outer, call})
			} else {
				u.other = true
			}
			return false
		}
		for _, stmt := range fn.Body {
			if invalid(stmt, fn, nil) {
				return false
			}
		}
	}
	if len(exits) == 0 || !propagateExits(pkg, uses, exits) {
		return false
	}
	// No source-level runtime uses remain. Keep the implicit bootstrap
	// dependency, but no checked import or init edge to runtime.
	pkg.Imports = slices.DeleteFunc(pkg.Imports, func(p *types.Pkg) bool { return p == runtimePkg })
	base.Ctxt.Imports = slices.DeleteFunc(base.Ctxt.Imports, func(p goobj.ImportedPkg) bool { return p.Pkg == "runtime" })
	return true
}

func propagateExits(pkg *ir.Package, uses map[*ir.Func]*exitUses, exits []exitSite) bool {
	sites := make(map[*ir.Func][]*ir.Node)
	helper := make(map[*ir.Func]bool)
	var roots []*ir.Func
	for len(exits) != 0 {
		site := exits[0]
		exits = exits[1:]
		fn := site.caller
		slot := exitStatement(site.parent, site.call)
		if slot == nil {
			return false
		}
		sites[fn] = append(sites[fn], slot)
		if len(sites[fn]) != 1 {
			continue
		}
		u := uses[fn]
		if u == nil || u.other || fn.Type().HasShape() || fn.Sym().Linkname != "" {
			return false
		}
		if u.launch {
			if len(u.calls) != 0 || !handoffWorker(fn) {
				return false
			}
			roots = append(roots, fn)
			continue
		}
		if len(u.calls) == 0 || fn.Type().NumResults() != 0 || fn.OClosure != nil || !privateHelper(fn) {
			return false
		}
		helper[fn] = true
		exits = append(exits, u.calls...)
	}
	// A disconnected cycle can give every helper a caller without
	// establishing that any of them executes on a worker.
	seen := make(map[*ir.Func]bool)
	for len(roots) != 0 {
		fn := roots[0]
		roots = roots[1:]
		if seen[fn] {
			continue
		}
		seen[fn] = true
		for _, slot := range sites[fn] {
			if target := directTarget(*slot); helper[target] {
				roots = append(roots, target)
			}
		}
	}
	if len(seen) != len(sites) {
		return false
	}
	for _, fn := range pkg.Funcs {
		if helper[fn] {
			replaceResults(fn, 0, types.TBOOL)
		}
	}
	proof := make(exitProof)
	for _, fn := range pkg.Funcs {
		if slots := sites[fn]; len(slots) != 0 {
			ir.WithFunc(fn, func() { lowerExitSites(fn, slots, helper, proof) })
		}
	}
	return proof.verify(pkg.Funcs, helper)
}

func lowerExitSites(fn *ir.Func, slots []*ir.Node, helper map[*ir.Func]bool, proof exitProof) {
	// Rewrite ordinary returns first. Append the fallthrough after
	// replacing every slot, since an append may relocate the body.
	if helper[fn] {
		for _, stmt := range fn.Body {
			ir.Visit(stmt, func(n ir.Node) {
				if r, ok := n.(*ir.ReturnStmt); ok {
					r.Results = ir.Nodes{ir.NewBool(r.Pos(), false)}
				}
			})
		}
	}
	for _, slot := range slots {
		call := (*slot).(*ir.CallExpr)
		pos := call.Pos()
		var result ir.Nodes
		if helper[fn] {
			result = ir.Nodes{ir.NewBool(pos, true)}
		}
		ret := typecheck.Stmt(ir.NewReturnStmt(pos, result))
		if helper[directTarget(call)] {
			call.SetType(types.Types[types.TBOOL])
			*slot = typecheck.Stmt(ir.NewIfStmt(pos, call, ir.Nodes{ret}, nil))
		} else {
			*slot = ret
		}
		proof[*slot] = exitEdge{fn, call}
	}
	if helper[fn] {
		fn.Body.Append(typecheck.Stmt(ir.NewReturnStmt(fn.Endlineno, ir.Nodes{ir.NewBool(fn.Endlineno, false)})))
	}
}

// Reuse the existing return path only for a complete statement. In
// particular, a loop post must not become a return statement.
func exitStatement(parent ir.Node, call *ir.CallExpr) *ir.Node {
	var list ir.Nodes
	switch n := parent.(type) {
	case *ir.Func:
		list = n.Body
	case *ir.BlockStmt:
		list = n.List
	case *ir.IfStmt:
		list = n.Body
		if i := slices.Index(n.Else, ir.Node(call)); i >= 0 {
			return &n.Else[i]
		}
	case *ir.ForStmt:
		list = n.Body
	case *ir.RangeStmt:
		list = n.Body
	case *ir.CaseClause:
		list = n.Body
	case *ir.CommClause:
		list = n.Body
	}
	if i := slices.Index(list, ir.Node(call)); i >= 0 {
		return &list[i]
	}
	return nil
}
