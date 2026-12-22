// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A lifted literal whose only operation is a direct worker call can
// launch that worker itself. This keeps channel operations, cancellation
// and deferred cleanup in a single scheduler entry.
type workerForwarder struct {
	launch          *ir.CallExpr
	wrapper, target *ir.Func
	args            ir.Nodes
	done            ir.Node
}

// Only move expressions over captured snapshots that cannot panic,
// allocate or observe shared state. Explicit go arguments have their
// own evaluation order and are handled by the ordinary lifting path.
func (tasks *taskChecks) planForwarder(launch *ir.CallExpr, wrapper *ir.Func) (workerForwarder, bool) {
	var zero workerForwarder
	if len(wrapper.Body) != 1 || len(launch.Args) != wrapper.Type().NumParams() ||
		len(launch.KeepAlive) != 0 || launch.RType != nil || launch.Reshape {
		return zero, false
	}
	call, ok := wrapper.Body[0].(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || call.GoDefer || call.IsDDD || call.Reshape ||
		len(call.Init()) != 0 || len(call.KeepAlive) != 0 || call.RType != nil || call.DeferAt != nil {
		return zero, false
	}
	target := directTarget(call)
	if !handoffWorker(target) || !concreteBody(target) || target == wrapper || call.Fun != target.Nname ||
		target.Sym().Linkname != "" || target.Pragma&^ir.Noinline != 0 || target.Nname.Addrtaken() || target.IsPackageInit() ||
		len(call.Args) != target.Type().NumParams() || tasks.completion[target] != nil {
		return zero, false
	}
	values := make(map[ir.Node]*ir.Name)
	for i, p := range wrapper.Type().Params() {
		param, _ := p.Nname.(*ir.Name)
		x, _ := launch.Args[i].(*ir.Name)
		if param == nil || param.Curfn != wrapper || x == nil || !types.Identical(param.Type(), x.Type()) || !x.Type().IsChan() && !ValueCapture(x.Type()) {
			return zero, false
		}
		values[param] = x
	}
	f := workerForwarder{launch: launch, wrapper: wrapper, target: target}
	if signal := tasks.completion[wrapper]; signal != nil {
		if types.IsExported(target.Sym().Name) || values[signal] == nil || ir.IsIntrinsicSym(target.Sym()) {
			return zero, false
		}
		f.done = values[signal]
		delete(values, signal)
	}
	// Substitute only into fresh trees. A channel argument may narrow
	// its direction, but must still identify a single captured handle.
	var replace func(ir.Node) ir.Node
	replace = func(n ir.Node) ir.Node {
		if x := values[n]; x != nil {
			return x
		}
		ir.EditChildrenWithHidden(n, replace)
		return n
	}
	for _, arg := range call.Args {
		if arg.Type().IsChan() {
			if values[workerChannel(arg)] == nil {
				return zero, false
			}
		} else if !stableOffset(arg) && arg.Op() != ir.ONAME && arg.Op() != ir.OLITERAL {
			return zero, false
		}
		if ir.Any(arg, func(n ir.Node) bool {
			return len(n.Init()) != 0 || n.Op() == ir.ONAME && values[n] == nil
		}) {
			return zero, false
		}
		f.args = append(f.args, replace(guardCopy(arg)))
	}
	return f, true
}

// Add a private completion parameter only if every use of the target
// comes from one of these launches and every launch needs a signal.
// Count hidden references and initializers before changing any signature.
func (tasks *taskChecks) forwardWorkers(pkg *ir.Package, sites []workerForwarder) {
	refs := functionReferences(pkg)
	joined := make(map[*ir.Func]int)
	for _, f := range sites {
		if f.done != nil && refs[f.wrapper] == 1 {
			joined[f.target]++
		}
	}
	removed := make(map[*ir.Func]bool)
	for _, f := range sites {
		if refs[f.wrapper] != 1 {
			continue
		}
		if f.done != nil {
			if refs[f.target] != joined[f.target] || !tasks.forwardCompletion(f.target, f.done) {
				continue
			}
			f.args = append(f.args, f.done)
			delete(tasks.completion, f.wrapper)
		}
		f.launch.Fun = f.target.Nname
		f.launch.Args = f.args
		removed[f.wrapper] = true
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool { return removed[fn] })
}

// All launches of the same entry share a signature. Each launch passes
// its own channel, which channelJoins checks against the matching wait.
func (tasks *taskChecks) forwardCompletion(fn *ir.Func, done ir.Node) bool {
	if p := tasks.completion[fn]; p != nil {
		return types.Identical(p.Type(), done.Type())
	}
	params := fn.Type().Params()
	n := len(params)
	if len(fn.Dcl) < n {
		return false
	}
	for i, p := range params {
		if x := fn.Dcl[i]; p.Nname != x || x.Curfn != fn || x.Class != ir.PPARAM {
			return false
		}
	}
	var extra workerParams
	tasks.completion[fn] = extra.add(fn, n, done)
	fn.Dcl = slices.Insert(fn.Dcl, n, extra.decls...)
	fn.Nname.SetType(types.NewSignature(nil, slices.Concat(params, extra.fields), nil))
	return true
}

// Count every reference before moving or specializing a private
// function, including hidden operands and package initializers.
func functionReferences(pkg *ir.Package) map[*ir.Func]int {
	refs := make(map[*ir.Func]int)
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC {
			refs[x.Func]++
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for _, fn := range pkg.Funcs {
		visit(fn)
	}
	for _, x := range pkg.Externs {
		if x.Defn != nil {
			visit(x.Defn)
		}
	}
	return refs
}
