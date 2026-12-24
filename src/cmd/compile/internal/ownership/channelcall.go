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

// Find private helpers used exclusively as synchronous call statements.
// Count references independently, including hidden operands, launches
// and function values. Never expand a recursive component.
func channelHelpers(pkg *ir.Package, frames methodFrames) (map[*ir.Func]int, int) {
	calls := make(map[*ir.Func]int)
	sizes := make(map[*ir.Func]int)
	total := 0
	for _, fn := range pkg.Funcs {
		if !frameScheduler(fn) {
			continue
		}
		before := total
		ir.Visit(fn, func(n ir.Node) {
			total++
			statementLists(n, func(body *ir.Nodes) {
				for _, stmt := range *body {
					call, ok := stmt.(*ir.CallExpr)
					if !ok || call.Op() != ir.OCALLFUNC {
						continue
					}
					if target := directTarget(call); handoffWorker(target) && concreteBody(target) {
						calls[target]++
					}
				}
			})
		})
		sizes[fn] = total - before
	}
	if len(calls) == 0 {
		return nil, 0
	}
	refs := functionReferences(pkg)
	helpers := make(map[*ir.Func]int)
	ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			if calls[fn] != 0 && calls[fn] == refs[fn] && sizes[fn] != 0 && (fn.Pragma == 0 || frames[fn] != nil) &&
				fn.Sym().Linkname == "" && !types.IsExported(fn.Sym().Name) && !fn.Nname.Addrtaken() {
				helpers[fn] = sizes[fn]
			}
		}
	})
	return helpers, total
}

// A synchronous call shares its caller's scheduler entry. Expose its
// channel operations before planning close permissions, packet layouts,
// cancellation and frame storage. Each call needs a fresh body because
// both declarations and cleanup records belong to the caller.
func expandChannelCalls(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func, frames methodFrames) {
	if base.Ctxt.Pkgpath != "main" || read == nil {
		return
	}
	helpers, size := channelHelpers(pkg, frames)
	if len(helpers) == 0 {
		return
	}
	// Bound duplication across repeated and nested calls by the size of
	// the original scheduler bodies, even for a diamond-shaped call graph.
	budget := 8 * size
	for _, caller := range pkg.Funcs {
		if helpers[caller] != 0 || !frameScheduler(caller) {
			continue
		}
		writes := indexOracle(caller)
		ir.WithFunc(caller, func() {
			rewriteStatements(caller, func(n ir.Node) ir.Nodes {
				call, ok := n.(*ir.CallExpr)
				if !ok || base.Errors() != 0 {
					return nil
				}
				target := directTarget(call)
				cost := helpers[target]
				if cost == 0 {
					return nil
				}
				budget -= cost
				if budget < 0 {
					reject(call, "channel call graph exceeds the checked expansion budget")
					return nil
				}
				if !channelArguments(caller, target, call, writes()) {
					reject(call, "channel helper requires distinct stable handles and scalar values")
					return nil
				}
				var fn *ir.Func
				if fresh := frames[target]; fresh != nil {
					fn = fresh()
				} else {
					fn = readFrame(pkg, target, read)
				}
				if fn == nil {
					reject(call, "channel helper requires a self-contained body")
					return nil
				}
				if !channelBody(fn) {
					reject(call, "channel helper requires local control flow and immutable channel parameters")
					return nil
				}
				adoptFrameLocals(caller, fn)
				body := bindFrameArguments(caller, fn, call, fn.Body)
				return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(call.Pos(), body))}
			})
		})
	}
	if base.Errors() == 0 {
		discardUnreferenced(pkg, func(fn *ir.Func) bool { return helpers[fn] != 0 })
	}
}

func channelArguments(caller, target *ir.Func, call *ir.CallExpr, writes *ir.ReassignOracle) bool {
	if call.Fun != target.Nname || len(call.Init()) != 0 || !synchronousCallback(call, nil) || call.Reshape {
		return false
	}
	var seen ir.NameSet
	for i, arg := range call.Args {
		typ := target.Type().Param(i).Type
		if !typ.IsChan() {
			if !types.Identical(typ, arg.Type()) || !localWord(arg) {
				return false
			}
			continue
		}
		ch := workerChannel(arg)
		if ch == nil || ch.Curfn != caller || ch.Class != ir.PAUTO && ch.Class != ir.PPARAM || ch.IsClosureVar() || ch.Addrtaken() ||
			!ch.Type().IsChan() || !types.Identical(ch.Type().Elem(), typ.Elem()) || !types.Identical(arg.Type(), typ) || seen.Has(ch) || writes.Reassigned(ch) {
			return false
		}
		seen.Add(ch)
	}
	return true
}

// A synchronous invocation acquires its own locals from the unified
// reader. The fresh body belongs to the caller, never to a callable
// symbol. Nested closures would require a separate environment.
func readFrame(pkg *ir.Package, target *ir.Func, read func(*ir.Package, *ir.Func) *ir.Func) *ir.Func {
	if read == nil {
		return nil
	}
	first := len(pkg.Funcs)
	fn := read(pkg, target)
	if fn == nil || len(pkg.Funcs) != first+1 || pkg.Funcs[first] != fn {
		return nil
	}
	pkg.Funcs = pkg.Funcs[:first]
	return fn
}

func frameParameters(fn *ir.Func) bool {
	writes := indexOracle(fn)
	for _, p := range fn.Type().Params() {
		x, _ := p.Nname.(*ir.Name)
		if x == nil || ir.IsBlank(x) || x.Addrtaken() || x.IsClosureVar() || x.Curfn != fn || x.Class != ir.PPARAM || p.Type.IsChan() && writes().Reassigned(x) {
			return false
		}
	}
	return true
}

func channelBody(fn *ir.Func) bool {
	if !frameParameters(fn) {
		return false
	}
	for _, x := range fn.Dcl {
		if x.Curfn != fn || x.IsClosureVar() || x.Class != ir.PAUTO && x.Class != ir.PPARAM {
			return false
		}
	}
	if ir.Any(fn, func(n ir.Node) bool {
		switch n.Op() {
		case ir.OGO, ir.ODEFER, ir.ORECOVER, ir.OCLOSURE, ir.OGOTO, ir.OLABEL:
			return true
		}
		return false
	}) {
		return false
	}
	return channelExits(fn.Body, true, false)
}

// At the end of a helper, falling through and returning are equivalent.
// In a terminal loop or switch an early return can instead break out of
// that construct. Do not redirect a return past an inner break target.
func channelExits(body ir.Nodes, tail, canBreak bool) bool {
	for i, n := range body {
		last := tail && i == len(body)-1
		if ret, ok := n.(*ir.ReturnStmt); ok {
			if len(ret.Results) != 0 || len(ret.Init()) != 0 {
				return false
			}
			switch {
			case last:
				body[i] = typecheck.Stmt(ir.NewBlockStmt(n.Pos(), nil))
			case canBreak:
				body[i] = typecheck.Stmt(ir.NewBranchStmt(n.Pos(), ir.OBREAK, nil))
			default:
				return false
			}
			continue
		}
		switch x := n.(type) {
		case *ir.BlockStmt:
			if !channelExits(x.List, last, canBreak) {
				return false
			}
		case *ir.IfStmt:
			if !channelExits(x.Body, last, canBreak) || !channelExits(x.Else, last, canBreak) {
				return false
			}
		case *ir.ForStmt:
			if !channelExits(x.Body, false, last) {
				return false
			}
		case *ir.RangeStmt:
			if !channelExits(x.Body, false, last) {
				return false
			}
		case *ir.SwitchStmt:
			for _, cc := range x.Cases {
				if !channelExits(cc.Body, last, last) {
					return false
				}
			}
		case *ir.SelectStmt:
			for _, cc := range x.Cases {
				if !channelExits(cc.Body, last, last) {
					return false
				}
			}
		}
	}
	return true
}
