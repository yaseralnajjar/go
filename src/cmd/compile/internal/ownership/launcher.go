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

// Each synchronous invocation that can launch a worker needs a separate
// set of locals, launch sites and cancellation edges. Plan all uses before
// editing any body. A call within a loop or a conditional operand cannot
// silently become an unconditional launch.
type launchFrame struct {
	callees []*ir.Func
	copies  int64
	cost    int64
}

type launchPlan map[*ir.Func]*launchFrame

type launchExpander struct {
	pkg     *ir.Package
	main    *ir.Func
	plan    launchPlan
	imports launchImports
	read    func(*ir.Package, *ir.Func) *ir.Func
}

// LowerLaunchers exposes all worker launches before imported call bodies
// are specialized for cancellation and checked against the entry frame.
func LowerLaunchers(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) {
	if base.Ctxt.Pkgpath != "main" {
		return
	}
	for _, main := range pkg.Funcs {
		if !frameMain(main) || !concreteBody(main) || !entryFrame(main) {
			continue
		}
		imports := importLaunchers(pkg, read)
		if base.Errors() != 0 {
			return
		}
		plan := planLaunchers(pkg, main, imports)
		for _, fn := range pkg.Funcs {
			if imports.source[fn] != nil && plan[fn] == nil {
				reject(fn, "imported launch requires direct synchronous entry calls")
				return
			}
		}
		if len(plan) == 0 {
			return
		}
		expander := launchExpander{pkg, main, plan, imports, read}
		ir.WithFunc(main, func() { expander.expand(main) })
		if base.Errors() != 0 {
			return
		}
		// No original symbol may survive as a call, a value, a hidden
		// argument or a reference from a package initializer.
		for fn, frame := range plan {
			if frame.copies != 0 {
				reject(fn, "incomplete launch frame expansion")
				return
			}
		}
		plan.remove(pkg)
		return
	}
}

func (plan launchPlan) remove(pkg *ir.Package) {
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool { return plan[fn] != nil })
	for fn, n := range functionReferences(pkg) {
		if n != 0 && plan[fn] != nil {
			reject(fn, "residual reference to a launch helper")
		}
	}
}

// Discover callees bottom up, then propagate invocation counts from
// main down. Count references in the source graph separately from calls
// in the expanded graph. Two invocations of a wrapper duplicate every
// launch in its body, including those in a shared descendant.
func planLaunchers(pkg *ir.Package, main *ir.Func, imports launchImports) launchPlan {
	plan := make(launchPlan)
	var order []*ir.Func
	ir.VisitFuncsBottomUp([]*ir.Func{main}, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			if !concreteBody(fn) || fn.Type().IsVariadic() || fn.Type().NumResults() > 1 {
				continue
			}
			if fn != main && imports.source[fn] == nil && !privateAction(fn) {
				continue
			}
			var calls []*ir.Func
			for _, stmt := range fn.Body {
				call, _ := launcherCall(stmt)
				if call != nil && plan[directTarget(call)] != nil {
					calls = append(calls, directTarget(call))
				}
			}
			if len(calls) == 0 && (fn == main || !ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGO })) {
				continue
			}
			plan[fn] = &launchFrame{callees: calls, cost: int64(recordCost(fn))}
			order = append(order, fn)
		}
	})
	if plan[main] == nil {
		return nil
	}
	if len(main.Body) > 1 && ir.Any(main, func(n ir.Node) bool {
		switch n.Op() {
		case ir.OGOTO, ir.OLABEL, ir.ODEFER, ir.OCLOSURE:
			return true
		}
		return false
	}) {
		return nil
	}
	if failed, overflow := plan.count(order, functionReferences(pkg)); failed != nil {
		if overflow {
			reject(failed, "launch call graph exceeds the checked expansion budget")
		}
		return nil
	}
	delete(plan, main)
	return plan
}

func privateAction(fn *ir.Func) bool {
	return fn.Pragma == 0 && fn.Sym().Linkname == "" && !types.IsExported(fn.Sym().Name) && !fn.Nname.Addrtaken() && !fn.IsPackageInit()
}

// count consumes each source edge once. Bound the expanded IR by a
// constant multiple of its source size before reading any extra bodies.
// Return the first unaccounted reference or excessive expansion.
func (plan launchPlan) count(order []*ir.Func, refs map[*ir.Func]int) (failed *ir.Func, overflow bool) {
	plan[order[len(order)-1]].copies = 1
	var budget int64
	for _, fn := range order {
		budget += 8 * plan[fn].cost
	}
	for _, fn := range slices.Backward(order) {
		frame := plan[fn]
		if frame.copies == 0 {
			delete(plan, fn)
			continue
		}
		if refs[fn] != 0 {
			return fn, false
		}
		if frame.copies > budget/frame.cost {
			return fn, true
		}
		budget -= frame.copies * frame.cost
		for _, target := range frame.callees {
			refs[target]--
			plan[target].copies += frame.copies
		}
	}
	return nil, false
}

// A replay uses the original export data and hence the original imported
// symbols. Resolve both spellings to the single node used for counting.
func (e *launchExpander) instance(target *ir.Func, frame *launchFrame) *ir.Func {
	frame.copies--
	fn := target
	original := e.imports.source[target]
	if frame.copies > 0 {
		source := target
		if original != nil {
			source = original
		}
		fn = readFrame(e.pkg, source, e.read)
		if fn == nil {
			return nil
		}
	}
	if original != nil {
		RecordTemplateCalls(e.pkg, fn)
	}
	if len(frame.callees) != 0 {
		e.expand(fn)
	}
	return fn
}

func (e *launchExpander) expand(caller *ir.Func) {
	var body ir.Nodes
	writes := indexOracle(caller)
	for i, stmt := range caller.Body {
		call, use := launcherCall(stmt)
		var target *ir.Func
		if call != nil {
			target = directTarget(call)
			if local := e.imports.local[target]; local != nil {
				target = local
			}
		}
		frame := e.plan[target]
		if frame == nil {
			body.Append(stmt)
			continue
		}
		if frame.copies <= 0 || !channelArguments(caller, directTarget(call), call, writes()) {
			reject(call, "launch helper requires distinct stable channels and scalar arguments")
			return
		}
		fn := e.instance(target, frame)
		if base.Errors() != 0 {
			return
		}
		if fn == nil {
			reject(call, "launch helper requires a self-contained body")
			return
		}
		tail := caller == e.main && use == nil && i+1 == len(caller.Body)
		stmts := launchBody(caller, fn, call, use, tail)
		if stmts == nil {
			reject(call, "launch helper requires local control flow and no live owner at the continuation")
			return
		}
		body.Append(stmts...)
		if use != nil {
			body.Append(stmt)
		}
	}
	caller.Body = body
}

func launchBody(caller, fn *ir.Func, call *ir.CallExpr, use *ir.Node, tail bool) ir.Nodes {
	body := fn.Body
	result := fn.Type().NumResults() == 1
	if !frameParameters(fn) || use != nil && !result {
		return nil
	}
	if result {
		t := fn.Type().Result(0)
		if t.Sym != nil || !scalar(t.Type) || launchTail(body, t.Type, nil) == nil {
			return nil
		}
	}
	if ir.Any(fn, func(v ir.Node) bool {
		switch v.Op() {
		case ir.ORETURN:
			return !result
		case ir.ODEFER, ir.ORECOVER, ir.OCLOSURE, ir.OGOTO, ir.OLABEL:
			return true
		}
		return false
	}) {
		return nil
	}
	for _, x := range fn.Dcl {
		if x.Class == ir.PPARAM || result && x.Class == ir.PPARAMOUT && x == fn.Type().Result(0).Nname {
			continue
		}
		if x.Class != ir.PAUTO || x.IsClosureVar() || x.Curfn != fn || !tail && !scalar(x.Type()) && !x.Type().IsChan() {
			return nil
		}
	}
	adoptFrameLocals(caller, fn)
	if result {
		pos := call.Pos()
		t := fn.Type().Result(0).Type
		decl := ir.NewAssignStmt(pos, nil, nil)
		tmp := bindOwnerSlot(caller, decl, t)
		body = launchTail(body, t, tmp)
		if body == nil {
			base.FatalfAt(pos, "ownership: launch exits changed during lowering")
		}
		if use != nil {
			*use = tmp
		}
		body = append(ir.Nodes{typecheck.Stmt(decl)}, body...)
	}
	return bindFrameArguments(caller, fn, call, body)
}

// Move the locals only after validating the entire frame. Parameters
// and results have their own binding rules at each call boundary.
func adoptFrameLocals(caller, fn *ir.Func) {
	for _, x := range fn.Dcl {
		if x.Class == ir.PAUTO {
			x.Curfn = caller
			caller.Dcl = append(caller.Dcl, x)
		}
	}
}

// Give each value parameter a fresh local. A verified immutable channel
// parameter denotes the same handle throughout the synchronous call.
func bindFrameArguments(caller, fn *ir.Func, call *ir.CallExpr, body ir.Nodes) ir.Nodes {
	return bindFrame(caller, fn, call, body, make(map[*ir.Name]*ir.Name))
}

func bindFrame(caller, fn *ir.Func, call *ir.CallExpr, body ir.Nodes, copies map[*ir.Name]*ir.Name) ir.Nodes {
	var prefix ir.Nodes
	for i, arg := range call.Args {
		if copies[fn.Type().Param(i).Nname.(*ir.Name)] != nil {
			continue
		}
		if arg.Type().IsChan() {
			copies[fn.Type().Param(i).Nname.(*ir.Name)] = workerChannel(arg)
			continue
		}
		pos := arg.Pos()
		x := caller.NewLocal(pos, typecheck.LookupNum(".launchArg", len(caller.Dcl)), arg.Type())
		as := ir.NewAssignStmt(pos, x, arg)
		as.Def = true
		x.Defn = as
		as.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, x))
		prefix.Append(typecheck.Stmt(as))
		copies[fn.Type().Param(i).Nname.(*ir.Name)] = x
	}
	var bind func(ir.Node) ir.Node
	bind = func(n ir.Node) ir.Node {
		if x, ok := n.(*ir.Name); ok {
			if y := copies[x]; y != nil {
				return y
			}
			return n
		}
		ir.EditChildrenWithHidden(n, bind)
		return n
	}
	for i, n := range body {
		body[i] = bind(n)
	}
	return append(prefix, body...)
}

func launchTail(body ir.Nodes, typ *types.Type, dst *ir.Name) ir.Nodes {
	return frameTail(body, typ, dst, launchResult)
}

// frameTail checks that every exit saves a scalar and reaches the
// caller's continuation. With dst == nil the tree is left intact.
// Visit guards backwards so each remaining suffix becomes exactly one
// else arm. Clip the prefix before appending the continuation to avoid
// overwriting that arm.
func frameTail(body ir.Nodes, typ *types.Type, dst *ir.Name, valid func(ir.Node) bool) ir.Nodes {
	if len(body) == 0 {
		return nil
	}
	i := len(body) - 1
	switch last := body[i].(type) {
	case *ir.ReturnStmt:
		value := singleReturn(last)
		if value == nil || !types.Identical(value.Type(), typ) || !valid(value) {
			return nil
		}
		if dst != nil {
			body[i] = typecheck.Stmt(ir.NewAssignStmt(last.Pos(), dst, value))
		}
	case *ir.BlockStmt:
		// The reader preserves explicit blocks, including an else block.
		if len(last.Init()) != 0 {
			return nil
		}
		inner := frameTail(last.List, typ, dst, valid)
		if inner == nil {
			return nil
		}
		if dst != nil {
			last.List = inner
		}
	case *ir.SelectStmt:
		// Selection has no fallthrough. Every completing arm must
		// initialize the same result before reaching the continuation.
		if len(last.Init()) != 0 || len(last.Cases) == 0 {
			return nil
		}
		for _, arm := range last.Cases {
			branch := frameTail(arm.Body, typ, dst, valid)
			if branch == nil {
				return nil
			}
			if dst != nil {
				arm.Body = branch
			}
		}
	case *ir.IfStmt:
		if len(last.Init()) != 0 || !valid(last.Cond) {
			return nil
		}
		left := frameTail(last.Body, typ, dst, valid)
		right := frameTail(last.Else, typ, dst, valid)
		if left == nil || right == nil {
			return nil
		}
		if dst != nil {
			last.Body, last.Else = left, right
		}
	default:
		return nil
	}
	for i--; i >= 0; i-- {
		if test, ok := body[i].(*ir.IfStmt); ok && exitsOnTrue(test) {
			if !valid(test.Cond) {
				return nil
			}
			left := frameTail(test.Body, typ, dst, valid)
			if left == nil {
				return nil
			}
			if dst != nil {
				test.Body, test.Else = left, body[i+1:]
				body = body[: i+1 : i+1]
			}
			continue
		}
		if ir.Any(body[i], func(n ir.Node) bool { return n.Op() == ir.ORETURN }) {
			return nil
		}
	}
	return body
}

// Evaluate the return expression before entering the continuation.
// Keep channel operations in Go order, including short-circuit tests.
// Lowering and channel analysis subsequently check the saved expression.
func launchResult(n ir.Node) bool {
	if len(n.Init()) != 0 {
		return false
	}
	switch n.Op() {
	case ir.ONAME, ir.OLITERAL:
		return scalar(n.Type())
	case ir.OLEN, ir.OCAP:
		return textTable(n.(*ir.UnaryExpr).X)
	case ir.ORECV:
		ch := n.(*ir.UnaryExpr).X
		return scalar(n.Type()) && ch.Op() == ir.ONAME && len(ch.Init()) == 0
	case ir.ONOT, ir.ONEG, ir.OPLUS:
		return launchResult(n.(*ir.UnaryExpr).X)
	case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE, ir.OADD, ir.OSUB, ir.OMUL, ir.OAND, ir.OOR, ir.OXOR:
		test := n.(*ir.BinaryExpr)
		return launchResult(test.X) && launchResult(test.Y)
	case ir.OANDAND, ir.OOROR:
		test := n.(*ir.LogicalExpr)
		return launchResult(test.X) && launchResult(test.Y)
	}
	return false
}

// Only the unconditional first operand can execute the launch body.
// Its result is consumed immediately and cannot carry an owner.
func launcherCall(n ir.Node) (*ir.CallExpr, *ir.Node) {
	if ret, ok := n.(*ir.ReturnStmt); ok {
		call, _ := singleReturn(ret).(*ir.CallExpr)
		if call != nil {
			return call, &ret.Results[0]
		}
		return nil, nil
	}
	if as, ok := n.(*ir.AssignStmt); ok && as.Op() == ir.OAS {
		x, _ := as.X.(*ir.Name)
		if x == nil || x.Class != ir.PAUTO || x.Addrtaken() || !plainResult(x.Type()) {
			return nil, nil
		}
		for _, init := range as.Init() {
			if d, ok := init.(*ir.Decl); !ok || d.X != x || len(d.Init()) != 0 {
				return nil, nil
			}
		}
		call, _ := as.Y.(*ir.CallExpr)
		return call, &as.Y
	}
	if test, ok := n.(*ir.IfStmt); ok && len(test.Init()) == 0 {
		operand := &test.Cond
		for len((*operand).Init()) == 0 {
			switch v := (*operand).(type) {
			case *ir.CallExpr:
				return v, operand
			case *ir.LogicalExpr:
				operand = &v.X
			case *ir.UnaryExpr:
				if v.Op() != ir.ONOT {
					return nil, nil
				}
				operand = &v.X
			case *ir.BinaryExpr:
				switch v.Op() {
				case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
					operand = &v.X
				default:
					return nil, nil
				}
			default:
				return nil, nil
			}
		}
	}
	call, _ := n.(*ir.CallExpr)
	return call, nil
}

// The unified reader represents an else block as a single statement,
// but puts the then statements directly in the conditional.
func launchArm(body ir.Nodes) ir.Nodes {
	if len(body) == 1 {
		if block, ok := body[0].(*ir.BlockStmt); ok && len(block.Init()) == 0 {
			return block.List
		}
	}
	return body
}

// Mark the path of final conditionals with launches in exactly one
// arm. Visit each statement once, including in a long else-if chain.
// The worker planner rejects any sites that remain inside a branch.
func markLaunchTail(body ir.Nodes, path map[*ir.IfStmt]bool) bool {
	found := false
	for i, stmt := range body {
		if br, ok := stmt.(*ir.IfStmt); ok && i == len(body)-1 {
			left := markLaunchTail(br.Body, path)
			right := markLaunchTail(launchArm(br.Else), path)
			if left != right {
				path[br] = left
			}
			return found || left || right
		}
		found = found || ir.Any(stmt, func(n ir.Node) bool { return n.Op() == ir.OGO })
	}
	return found
}

// A final branch in main has no continuation other than return.
// Make the non-launching arm exit explicitly. This gives channel,
// capture and shutdown planning a single ordered sequence of launches
// without moving any work across a guard. Run after result projections
// have installed their local bindings on the successful edge.
func normalizeLaunchTail(fn *ir.Func) {
	if len(fn.Body) == 0 || fn.Body[len(fn.Body)-1].Op() != ir.OIF {
		return
	}
	path := make(map[*ir.IfStmt]bool)
	markLaunchTail(fn.Body, path)
	for len(fn.Body) != 0 {
		i := len(fn.Body) - 1
		branch, _ := fn.Body[i].(*ir.IfStmt)
		then, ok := path[branch]
		if !ok {
			return
		}
		if then {
			branch.Cond = typecheck.Expr(ir.NewUnaryExpr(branch.Cond.Pos(), ir.ONOT, branch.Cond))
			branch.Body, branch.Else = branch.Else, branch.Body
		}
		tail := launchArm(branch.Else)
		branch.Else = nil
		if len(branch.Body) == 0 || branch.Body[len(branch.Body)-1].Op() != ir.ORETURN {
			branch.Body.Append(typecheck.Stmt(ir.NewReturnStmt(branch.Pos(), nil)))
		}
		fn.Body = append(fn.Body[:i], ir.TakeInit(branch)...)
		fn.Body = append(fn.Body, branch)
		fn.Body = append(fn.Body, tail...)
	}
}
