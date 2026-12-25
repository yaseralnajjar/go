// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"sync"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// lastScalarWrites records the last top-level statement that might
// modify each local. A closure can outlive its creation statement,
// so writes through captures have no finite end here. A jump could
// re-enter the prefix after publication.
func lastScalarWrites(fn *ir.Func) map[*ir.Name]int {
	last := make(map[*ir.Name]int)
	var scan func(ir.Node, int) bool
	scan = func(n ir.Node, end int) bool {
		if n.Op() == ir.OGOTO {
			return true
		}
		if lit, ok := n.(*ir.ClosureExpr); ok {
			if scan(lit.Func, len(fn.Body)) {
				return true
			}
		}
		writesTarget(n, func(dst ir.Node) bool {
			if x, ok := dst.(*ir.Name); ok && x.Type() != nil && scalar(x.Type()) {
				root := x.Canonical()
				if root.Curfn == fn {
					last[root] = max(last[root], end)
				}
			}
			return false
		})
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return scan(child, end) })
	}
	for i, stmt := range fn.Body {
		if scan(stmt, i+1) {
			return nil
		}
	}
	return last
}

// Lift direct go literals into ordinary worker entries before planning
// close rights, argument storage, and cancellation. Never retain a
// pointer into the launching frame. A channel capture becomes a handle
// and a single-definition value becomes a per-launch snapshot.
func lowerWorkerLiterals(pkg *ir.Package, tasks *taskChecks) {
	if base.Ctxt.Pkgpath != "main" {
		return
	}
	for _, fn := range pkg.Funcs {
		if fn.Sym().Name != "main" || !concreteBody(fn) {
			continue
		}
		var writes *ir.ReassignOracle
		var forwarders []workerForwarder
		last := sync.OnceValue(func() map[*ir.Name]int { return lastScalarWrites(fn) })
		for i, w := range tasks.workerStarts(fn.Body) {
			goStmt := w.site
			call, ok := goStmt.Call.(*ir.CallExpr)
			if !ok || call.Op() != ir.OCALLFUNC || len(call.Init()) != 0 || call.IsDDD {
				continue
			}
			lit, ok := call.Fun.(*ir.ClosureExpr)
			if !ok || len(lit.Init()) != 0 || lit.Func.ClosureParent != fn || lit.Func.OClosure != lit {
				continue
			}
			if writes == nil {
				writes = new(ir.ReassignOracle)
				writes.Init(fn)
			}
			// A scalar may have changed while preparing a request.
			// Freeze it only if every write precedes the entire launch
			// statement, including all arguments and loop iterations.
			for _, v := range lit.Func.ClosureVars {
				x := workerSource(lit.Func, v, w.loop, w.outer)
				if x == nil || !scalar(x.Type()) || !writes.Reassigned(x) || tasks.snapshots[v] {
					continue
				}
				if end, ok := last()[x]; ok && end <= i {
					if tasks.snapshots == nil {
						tasks.snapshots = make(map[*ir.Name]bool)
					}
					tasks.snapshots[v] = true
				}
			}
			capturesOnly := len(call.Args) == 0
			if !liftWorker(call, lit.Func, w.loop, w.outer, writes, tasks) {
				reject(goStmt, "goroutines are unsupported for this worker signature or capture")
				continue
			}
			if capturesOnly {
				if f, ok := tasks.planForwarder(call, lit.Func); ok {
					forwarders = append(forwarders, f)
				}
			}
		}
		if len(forwarders) != 0 {
			tasks.forwardWorkers(pkg, forwarders)
			return
		}
	}
}

// The original argument list remains in evaluation order between
// captured channels and captured pointer-free values. Both groups contain
// only names whose values cannot change while evaluating the call.
type workerParams struct {
	fields []*types.Field
	decls  []*ir.Name
	args   ir.Nodes
}

func (g *workerParams) add(fn *ir.Func, index int, arg ir.Node) *ir.Name {
	p := ir.NewNameAt(arg.Pos(), typecheck.LookupNum(".capture", index), arg.Type())
	p.Class, p.Curfn = ir.PPARAM, fn
	f := types.NewField(p.Pos(), p.Sym(), p.Type())
	f.Nname = p
	g.fields = append(g.fields, f)
	g.decls = append(g.decls, p)
	g.args = append(g.args, arg)
	return p
}

func liftWorker(call *ir.CallExpr, fn *ir.Func, loop, outer *ir.RangeStmt, writes *ir.ReassignOracle, tasks *taskChecks) bool {
	sig := fn.Type()
	if sig.IsVariadic() || sig.NumResults() != 0 || sig.NumParams() != len(call.Args) || sig.Recv() != nil || sig.HasShape() {
		return false
	}
	// Lift registered children first so that forwarding a capture
	// becomes a direct reference in the enclosing worker.
	if tasks.completion[fn] != nil {
		for _, edge := range tasks.registrations[fn] {
			site, r := edge.site, edge.loop
			child := taskLiteral(site, fn)
			if child == nil || tasks.completion[child] == nil {
				return false
			}
			var local ir.ReassignOracle
			local.Init(fn)
			if !liftWorker(site.Call.(*ir.CallExpr), child, r, nil, &local, tasks) {
				return false
			}
		}
	}
	// A nested literal with no captures (for example, a recovery
	// guard) does not need any references into the lifted frame.
	if ir.Any(fn, func(n ir.Node) bool {
		lit, ok := n.(*ir.ClosureExpr)
		return ok && len(lit.Func.ClosureVars) != 0
	}) {
		return false
	}
	var handles, values workerParams
	params := make(map[ir.Node]*ir.Name)
	for _, v := range fn.ClosureVars {
		x := workerSource(fn, v, loop, outer)
		if tasks.forwardedInput(fn, v) {
			if writesIndices(fn.Body, v, nil) {
				return false
			}
			x = v.Outer
		} else if x == nil || writes.Reassigned(x) && !tasks.snapshots[v] {
			return false
		}
		index := len(handles.fields) + len(values.fields)
		switch {
		case x.Type().IsChan():
			params[v] = handles.add(fn, index, x)
		case x.Type().IsPtr() && tasks.snapshots[v]:
			if writes.Reassigned(x) || !tasks.captureReads(fn, v, index, &values, params) {
				return false
			}
		case launchOwnerType(x.Type()) && loop == nil && outer == nil:
			// A single definition fixes the captured value, not its
			// contents. Pass the name to lowerLaunchOwners. The send
			// must still prove exclusive access and consume the owner.
			params[v] = values.add(fn, index, x)
		case ValueCapture(x.Type()):
			params[v] = values.add(fn, index, x)
			// The snapshot is immutable at every link of a worker tree.
			// Carry its bound to the actual parameter audited after lifting.
			if indices := typecheck.Target.OwnershipCellIndices; indices[x.Canonical()].Origin != nil {
				indices[params[v]] = indices[x.Canonical()]
			}
		default:
			return false
		}
	}
	// Substitute borrowed handles just like ordinary IR operands.
	// The frame owns the deadline slot, never the shared signal.
	for x, timer := range tasks.signals[fn] {
		if timer.Gate != nil {
			gate := params[timer.Gate]
			if gate == nil {
				return false
			}
			timer.Gate = gate
			tasks.signals[fn][x] = timer
		}
	}
	if ch := tasks.completion[fn]; ch != nil {
		if params[ch] == nil {
			return false
		}
		tasks.completion[fn] = params[ch]
	}
	var replace func(ir.Node) ir.Node
	replace = func(n ir.Node) ir.Node {
		if p := params[n]; p != nil {
			return p
		}
		ir.EditChildrenWithHidden(n, replace)
		return n
	}
	for _, stmt := range fn.Body {
		ir.EditChildrenWithHidden(stmt, replace)
	}
	n := sig.NumParams()
	fn.Dcl = slices.Concat(handles.decls, fn.Dcl[:n], values.decls, fn.Dcl[n:])
	fn.ClosureVars = nil
	fn.OClosure = nil
	fn.ClosureParent = nil
	fn.SetNeedctxt(false)
	fn.Nname.SetType(types.NewSignature(nil, slices.Concat(handles.fields, sig.Params(), values.fields), nil))
	call.Fun = fn.Nname
	call.Args = slices.Concat(handles.args, call.Args, values.args)
	return true
}

// A registered child can take a value or handle from its parent's
// input record. Validate each link separately, up to the declaration
// that established the immutable snapshot.
func (tasks *taskChecks) forwardedInput(fn *ir.Func, v *ir.Name) bool {
	x := v.Outer
	return x != nil && x.IsClosureVar() && v.Curfn == fn && x.Curfn == fn.ClosureParent &&
		tasks.completion[fn] != nil && tasks.completion[fn.ClosureParent] != nil &&
		v.Canonical() == x.Canonical() && !x.Addrtaken() && !v.Addrtaken() &&
		(x.Type().IsChan() || childValue(x.Type()))
}

// Both the lock audit and worker lifting must use the same source and
// iteration identity. Prior to Go 1.22 a loop could reuse one variable.
func workerSource(fn *ir.Func, v *ir.Name, loop, outer *ir.RangeStmt) *ir.Name {
	x := v.Outer
	if x == nil || x.Curfn != fn.ClosureParent || x.Class != ir.PAUTO || x.AutoTemp() || x.IsClosureVar() || v.Canonical() != x || x.Addrtaken() || v.Addrtaken() {
		return nil
	}
	if r, ok := x.Defn.(*ir.RangeStmt); ok && (loop != r && outer != r || !r.Def || !r.DistinctVars || r.Key != x && r.Value != x) {
		return nil
	}
	return x
}
