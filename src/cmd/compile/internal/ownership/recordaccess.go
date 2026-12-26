// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/staticinit"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A record carrying an error may need two independent slots for its
// text and identity. Expose field transfers before splitting the record
// so a method sees exactly the same bindings as its caller.
func recordAccessMethod(fn *ir.Func) bool {
	return fn.Type().Recv() != nil && recordTransferSignature(fn)
}

// The signature determines which inputs name records and which are
// passed by value. Only the body can prove the operations on each root.
// Mutable buffer headers, dispatch and errors need the actual caller
// bindings before their ownership effects can be inferred.
func recordTransferInputs(fn *ir.Func, buffers bool) bool {
	t := fn.Type()
	if t.HasShape() || t.IsVariadic() || fn.Wrapper() || fn.ABIWrapper() ||
		fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || ir.IsIntrinsicSym(fn.Sym()) ||
		t.Recv() != nil && !recordReceiver(t.Recv().Type) {
		return false
	}
	found := false
	for _, p := range t.RecvParams() {
		if scalar(p.Type) || p.Type == types.ErrorType || view(p.Type) || templateParameter(p.Type) {
			continue
		}
		if !recordReceiver(p.Type) {
			return false
		}
		if !found {
			for _, f := range p.Type.Elem().Fields() {
				if f.Type == types.ErrorType || interfaceParameterType(f.Type) || callbackContract(f.Type) ||
					buffers && p == t.Recv() && fixedSlice(f.Type) && !builderMethod(fn) {
					found = true
					break
				}
			}
		}
	}
	return found
}

func recordTransferSignature(fn *ir.Func) bool {
	if !recordTransferInputs(fn, true) {
		return false
	}
	t := fn.Type()
	// A returned view remains a borrow at the call site. Keep the
	// ordinary result convention for scalar fields and a trailing error.
	results := t.Results()
	// A text result may select borrowed input or a snapshot of the
	// writable buffer. Check the actual lifetime in the caller.
	if len(results) == 1 && results[0].Sym == nil && results[0].Type.IsString() && t.Recv() != nil && textRecord(t.Recv().Type) {
		return true
	}
	for i, r := range results {
		if r.Sym != nil && r.Sym.IsBlank() {
			return false
		}
		if i == len(results)-1 && r.Type == types.ErrorType {
			results = results[:i]
			break
		}
		if !scalar(r.Type) && !view(r.Type) {
			return false
		}
	}
	return scalarResults(t) || errorSignature(t) || sliceResultType(results) != nil
}

// The front end represents a tuple call with a temporary assignment
// on its first result. Only unpack the exact verified sequence. A final
// call after independent scalar results can also be expanded in place.
func recordAccessCall(fn *ir.Func, stmt ir.Node) *ir.CallExpr {
	return boundFrameCall(fn, stmt, recordResultBindings)
}

func boundFrameCall(fn *ir.Func, stmt ir.Node, bindings func(*ir.Func, *ir.AssignListStmt) bool) *ir.CallExpr {
	var values ir.Nodes
	switch n := stmt.(type) {
	case *ir.CallExpr:
		return n
	case *ir.AssignStmt:
		dst, ok := n.X.(*ir.Name)
		if !ok || len(n.Init()) != 0 && !recordDecl(n, dst) {
			return nil
		}
		values = ir.Nodes{n.Y}
	case *ir.AssignListStmt:
		if !bindings(fn, n) {
			return nil
		}
		values = n.Rhs
	case *ir.ReturnStmt:
		if len(n.Init()) != 0 {
			return nil
		}
		values = n.Results
	}
	if len(values) == 0 || values[0] == nil {
		return nil
	}
	if inner := resultCallInit(values[0]); inner != nil {
		if !inner.Def || len(inner.Rhs) != 1 {
			return nil
		}
		call, _ := inner.Rhs[0].(*ir.CallExpr)
		if !directErrorCall(call) || !verifiedResultTemps(fn, call.Fun.Type(), inner, values) {
			return nil
		}
		return call
	}
	for _, v := range values[:len(values)-1] {
		if !stableRecordResult(fn, v) {
			return nil
		}
	}
	call, _ := values[len(values)-1].(*ir.CallExpr)
	if !directErrorCall(call) || call.Fun.Type().NumResults() != 1 {
		return nil
	}
	return call
}

// A tuple can replace existing locals as well as introduce new ones.
// No destination may evaluate an address or retain a hidden alias.
// An update must snapshot all results before its first store.
func recordResultBindings(fn *ir.Func, as *ir.AssignListStmt) bool {
	if freshBindings(fn, as) {
		return true
	}
	if _, ok := assignmentDecls(fn, as); !ok || len(as.Lhs) < 2 {
		return false
	}
	for _, dst := range as.Lhs {
		if ir.IsBlank(dst) {
			continue
		}
		x, ok := dst.(*ir.Name)
		if !ok || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() ||
			x.Class != ir.PPARAMOUT && (x.Class != ir.PAUTO || !sourceName(fn, x)) {
			return false
		}
	}
	return true
}

// A private named result may write directly to an existing local when
// the call cannot observe the old destination and every path overwrites
// the result before reading it. This keeps the selected backing store
// visible across a loop instead of manufacturing an owner transfer.
func recordOutput(fn *ir.Func, stmt ir.Node, call *ir.CallExpr, i int, result *ir.Name) *ir.Name {
	as, ok := stmt.(*ir.AssignListStmt)
	if !ok || len(as.Lhs) != fn.Type().NumResults() || !view(result.Type()) {
		return nil
	}
	x, ok := as.Lhs[i].(*ir.Name)
	if !ok || !zeroSliceLocal(x) || ir.IsBlank(x) || !types.IdenticalStrict(x.Type(), result.Type()) ||
		ir.Any(call, func(n ir.Node) bool { return n == x }) {
		return nil
	}
	for j, dst := range as.Lhs {
		if j != i && dst == x {
			return nil
		}
	}
	ret, ok := fn.Body[len(fn.Body)-1].(*ir.ReturnStmt)
	if !ok {
		return nil
	}
	if values := recordReturnValues(fn, ret); len(values) != len(as.Lhs) || values[i] != result || !writtenBeforeRead(fn, result) {
		return nil
	}
	return x
}

func writtenBeforeRead(fn *ir.Func, result *ir.Name) bool {
	g := newForwardGraph()
	f := g.forward
	reads := make(map[*flowPoint]bool)
	f.operand = func(n ir.Node, p *flowPoint) {
		if n == result {
			reads[p] = true
		}
	}
	end := new(flowPoint)
	entry := g.list(fn.Body, end, flowTargets{})
	if !g.valid || entry == nil {
		return false
	}
	seen := make(map[*flowPoint]bool)
	work := []*flowPoint{entry}
	for len(work) != 0 {
		i := len(work) - 1
		p := work[i]
		work = work[:i]
		if seen[p] {
			continue
		}
		seen[p] = true
		n := f.stmt[p]
		if as, ok := n.(*ir.AssignStmt); ok && as.X == result && as.Y != nil {
			if ir.Any(as.Y, func(v ir.Node) bool { return v == result }) {
				return false
			}
			continue
		}
		if reads[p] || p == end || n != nil && n.Op() == ir.ORETURN {
			return false
		}
		work = append(work, f.next[p]...)
	}
	return true
}

// A trailing call can update the receiver. Earlier operands must be
// independent of the receiver and safe to evaluate after that call.
func stableRecordResult(fn *ir.Func, n ir.Node) bool {
	if len(n.Init()) != 0 || !scalar(n.Type()) {
		return false
	}
	switch n := n.(type) {
	case *ir.Name:
		return n.Curfn == fn && !n.Addrtaken() && !n.IsClosureVar() &&
			(n.Class == ir.PAUTO || n.Class == ir.PPARAM || n.Class == ir.PPARAMOUT)
	case *ir.BinaryExpr:
		return n.Type().IsInteger() && n.RType == nil && nonTrappingArithmetic(n.Op()) &&
			stableRecordResult(fn, n.X) && stableRecordResult(fn, n.Y)
	}
	return n.Op() == ir.OLITERAL
}

// A field transfer may delegate to other methods on any of its records.
// Check callees first. A private copy from the unified reader has an
// explicit receiver and must earn exactly the same proof as its source.
func recordTransfers(pkg *ir.Package, initializers map[*ir.Func]*recordInit) recordMethods {
	candidate := make(map[*ir.Func]bool)
	var candidates []*ir.Func
	var size int
	for _, fn := range pkg.Funcs {
		if !concreteDeclaration(fn) {
			continue
		}
		method := pkg.OwnershipMethodOrigins[fn]
		if method == nil {
			method = fn
		}
		// Whole-record replacement needs a new receiver identity.
		// Keep the original literal intact for lowerRecordResets.
		if resetMethod(method) && resetBody(fn) != nil {
			continue
		}
		if recordTransferSignature(method) && recordForwardingInputs(fn) {
			candidates = append(candidates, fn)
			candidate[fn] = true
			size += recordCost(fn)
		} else if method != fn && initializerMethod(method) {
			reject(fn, "cannot validate record initializer method")
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	// Bound duplication through diamonds, as for channel helpers.
	budget := 8 * size
	methods := make(recordMethods)
	ir.VisitFuncsBottomUp(candidates, func(group []*ir.Func, recursive bool) {
		for _, fn := range group {
			if !candidate[fn] {
				continue // a callee outside the candidate set
			}
			composed := false
			ir.WithFunc(fn, func() {
				if len(initializers) != 0 {
					composed = expandRecordStores(fn, initializers)
				}
				if !recursive && len(methods) != 0 {
					methods.bindOperands(fn)
					composed = methods.compose(fn, &budget) || composed
				}
			})
			if !recordAccessBody(fn) {
				if composed || pkg.OwnershipMethodOrigins[fn] != nil {
					reject(fn, "invalid record field transfer template")
				}
				continue
			}
			guard := recordIdentityGuard(fn)
			if guard {
				fn.Body = fn.Body[1:]
			}
			ir.WithFunc(fn, func() {
				if joinRecordReturns(fn) && !recordAccessBody(fn) {
					reject(fn, "invalid record field transfer after joining returns")
				}
			})
			methods[fn] = recordTransfer{target: fn, identity: guard, cost: recordCost(fn), query: recordQuery(fn)}
			markTemplate(pkg, fn)
		}
	})
	return methods
}

type recordTransfer struct {
	identity bool // skip the call for an identical receiver and argument
	target   *ir.Func
	query    ir.Node // pure expression projected without separating the guard
	cost     int     // node count after composition
}
type recordMethods map[*ir.Func]recordTransfer

func recordCost(n ir.Node) int {
	size := 0
	ir.Visit(n, func(ir.Node) { size++ })
	return size
}

func (methods recordMethods) call(fn *ir.Func, stmt ir.Node) (*ir.CallExpr, recordTransfer) {
	call := boundFrameCall(fn, stmt, frameResultBindings)
	if !directErrorCall(call) || call.RType != nil {
		return nil, recordTransfer{}
	}
	plan, ok := methods[errorTarget(call)]
	if !ok {
		return nil, recordTransfer{}
	}
	params := plan.target.Type().RecvParams()
	if len(call.Args) != len(params) {
		return nil, recordTransfer{}
	}
	return call, plan
}

// A call in an if initializer runs once before the test. Keep the
// expanded bindings within the original scope, including on the
// false edge and when composing a method inside another template.
func rewriteRecordCalls(fn *ir.Func, expand func(ir.Node) ir.Nodes) {
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		if branch, ok := stmt.(*ir.IfStmt); ok && len(branch.Init()) == 1 {
			if init := expand(branch.Init()[0]); len(init) > 0 {
				branch.SetInit(nil)
				return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(branch.Pos(), append(init, branch)))}
			}
		}
		return expand(stmt)
	})
}

// Compose only through unchanged record parameters. A callee may
// reorder or repeat them. The resulting body must still pass the
// field verifier with the caller's original set of parameters.
func (methods recordMethods) compose(fn *ir.Func, budget *int) bool {
	var roots ir.NameSet
	for _, p := range fn.Type().RecvParams() {
		if !recordReceiver(p.Type) {
			continue
		}
		x, ok := p.Nname.(*ir.Name)
		if !ok || x.Class != ir.PPARAM || x.Curfn != fn || x.IsClosureVar() || x.Addrtaken() || ir.Reassigned(x) {
			return false
		}
		roots.Add(x)
	}
	resolve := func(arg ir.Node) *ir.Name {
		x, ok := arg.(*ir.Name)
		if !ok || !roots.Has(x) {
			return nil
		}
		return x
	}
	methods.projectReads(fn, resolve, budget)
	// Keep an initializer in the scope of both arms. Verify it like
	// any other statement, including after composing a nested call.
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		branch, ok := stmt.(*ir.IfStmt)
		if !ok || len(branch.Init()) == 0 {
			return nil
		}
		init := branch.Init()
		branch.SetInit(nil)
		return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(branch.Pos(), append(init, branch)))}
	})
	composed := false
	rewriteRecordCalls(fn, func(stmt ir.Node) ir.Nodes {
		call, plan := methods.call(fn, stmt)
		if call == nil {
			return nil
		}
		if plan.cost > *budget {
			reject(call, "record method graph exceeds the checked expansion budget")
			return nil
		}
		body := plan.expand(fn, stmt, call, resolve)
		if len(body) != 0 {
			*budget -= plan.cost
			composed = true
		}
		return body
	})
	return composed
}

func (d *dispatchRecords) lowerRecordAccesses(pkg *ir.Package, initializers map[*ir.Func]*recordInit) recordMethods {
	methods := recordTransfers(pkg, initializers)
	if len(methods) == 0 {
		return nil
	}
	for _, fn := range pkg.Funcs {
		if _, ok := methods[fn]; ok || !concreteCaller(fn) {
			continue
		}
		d.projectMethods(fn, methods)
	}
	return methods
}

func (d *dispatchRecords) projectMethods(fn *ir.Func, methods recordMethods) {
	ir.WithFunc(fn, func() {
		methods.bindOperands(fn)
		var addressed ir.NameSet
		resolve := func(arg ir.Node) *ir.Name {
			return localRecordReceiver(fn, arg, &addressed)
		}
		methods.projectReads(fn, resolve, nil)
		expand := func(stmt ir.Node) ir.Nodes {
			call, plan := methods.call(fn, stmt)
			if call == nil {
				return nil
			}
			return plan.expand(fn, stmt, call, resolve)
		}
		rewriteRecordCalls(fn, expand)
		checkRecordAddresses(fn, addressed)
		// Project newly private receivers along with dispatch records.
		// Slice conversions and loan inference must see the fields
		// of a literal before either is lowered.
		for x := range addressed {
			d.projected.Add(x)
		}
	})
}

func localRecordReceiver(fn *ir.Func, arg ir.Node, addressed *ir.NameSet) *ir.Name {
	if addr, ok := arg.(*ir.AddrExpr); ok && addr.Op() == ir.OADDR && len(addr.Init()) == 0 {
		arg = addr.X
	}
	x, ok := arg.(*ir.Name)
	if !ok || x.Curfn != fn || x.Class != ir.PAUTO || x.AutoTemp() || x.IsClosureVar() {
		return nil
	}
	if x.Type().IsPtr() {
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || as.X != x || !as.Def || !recordAllocation(fn, as.Y) || ir.Reassigned(x) {
			return nil
		}
	} else {
		addressed.Add(x)
	}
	return x
}

func (plan recordTransfer) expand(fn *ir.Func, stmt ir.Node, call *ir.CallExpr, resolve func(ir.Node) *ir.Name) ir.Nodes {
	target := plan.target
	pos := call.Pos()
	if plan.identity {
		recv, arg := call.Args[0], call.Args[1]
		if !disjointReceiver(arg, recv.Type()) {
			box, ok := arg.(*ir.ConvExpr)
			if ok && recordBox(box, target.Type().RecvParams()[1].Type) && sameRecord(recv, box.X) && resolve(recv) != nil {
				return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(pos, nil))}
			}
			return nil
		}
	}
	var inputs ir.Nodes
	locals := make(map[*ir.Name]ir.Node)
	if !bindRecordInputs(fn, target, call, resolve, locals, &inputs) {
		return nil
	}
	// Named outputs start at zero on every invocation, even for a
	// discarded result. Reuse only a destination whose old value is dead.
	var placed ir.NameSet
	for i, f := range target.Type().Results() {
		if f.Sym != nil {
			r := f.Nname.(*ir.Name)
			if dst := recordOutput(target, stmt, call, i, r); dst != nil {
				locals[r] = dst
				placed.Add(dst)
				continue
			}
			as := ir.NewAssignStmt(pos, nil, nil)
			if view(f.Type) {
				locals[f.Nname.(*ir.Name)] = emptySliceSlot(fn, as, f.Type)
			} else {
				as.Y = ir.NewZero(pos, f.Type)
				locals[f.Nname.(*ir.Name)] = bindOwnerSlot(fn, as, f.Type)
			}
			inputs.Append(typecheck.Stmt(as))
		}
	}
	project := recordProjector(call, locals)
	var emit func(ir.Nodes) ir.Nodes
	emit = func(list ir.Nodes) ir.Nodes {
		var body ir.Nodes
		snapshot := func(src ir.Node) *ir.Name {
			as := ir.NewAssignStmt(pos, nil, project(src))
			slot := bindOwnerSlot(fn, as, src.Type())
			body.Append(typecheck.Stmt(as))
			return slot
		}
		for _, op := range list {
			switch n := op.(type) {
			case *ir.BlockStmt:
				body.Append(typecheck.Stmt(ir.NewBlockStmt(pos, emit(n.List))))
			case *ir.IfStmt:
				body.Append(typecheck.Stmt(ir.NewIfStmt(pos, project(n.Cond), emit(n.Body), emit(n.Else))))
			case *ir.BranchStmt:
				body.Append(ir.NewBranchStmt(pos, n.Op(), nil))
			case *ir.ForStmt:
				init := emit(n.Init())
				loop := emit(n.Body)
				var post ir.Node
				if n.Post != nil {
					// The verifier permits a single compound assignment.
					post = emit(ir.Nodes{n.Post})[0]
				}
				var cond ir.Node
				if n.Cond != nil {
					cond = project(n.Cond)
				}
				init.Append(typecheck.Stmt(ir.NewForStmt(pos, nil, cond, post, loop, false)))
				body.Append(typecheck.Stmt(ir.NewBlockStmt(pos, init)))
			case *ir.AssignOpStmt:
				body.Append(typecheck.Stmt(ir.NewAssignOpStmt(pos, n.AsOp, project(n.X), project(n.Y))))
			case *ir.AssignStmt:
				if n.Y == nil && view(n.X.Type()) {
					as := ir.NewAssignStmt(pos, nil, nil)
					locals[n.X.(*ir.Name)] = emptySliceSlot(fn, as, n.X.Type())
					body.Append(typecheck.Stmt(as))
				} else if n.Y == nil {
					locals[n.X.(*ir.Name)] = snapshot(ir.NewZero(pos, n.X.Type()))
				} else if n.Def {
					locals[n.X.(*ir.Name)] = snapshot(n.Y)
				} else {
					rhs := project(n.Y)
					if s, ok := rhs.(*ir.SliceExpr); ok {
						bindViewBases(fn, s, &body)
					}
					body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, project(n.X), rhs)))
				}
			case *ir.AssignListStmt:
				// Snapshot the whole right side before changing any
				// field. Commit repeated destinations from left to right.
				var values ir.Nodes
				if call := resultInvocation(n.Rhs); call != nil {
					values = bindRecordCall(fn, project(call).(*ir.CallExpr), &body)
				} else {
					for _, v := range n.Rhs {
						values.Append(snapshot(v))
					}
				}
				for i, x := range n.Lhs {
					if n.Def {
						locals[x.(*ir.Name)] = values[i].(*ir.Name)
					} else {
						body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, project(x), values[i])))
					}
				}
			case *ir.CallExpr, *ir.BinaryExpr, *ir.UnaryExpr:
				body.Append(project(n))
			case *ir.ReturnStmt:
				// A discarded call still executes every preceding store.
				// Evaluate its results too, including package sentinels.
				values := recordReturnValues(target, n)
				if call := resultInvocation(values); call != nil {
					values = bindRecordCall(fn, project(call).(*ir.CallExpr), &body)
				}
				if len(values) == 0 {
					continue
				}
				replace := func(dst ir.Nodes) {
					for i, v := range values {
						dst[len(dst)-len(values)+i] = project(v)
					}
				}
				switch dst := stmt.(type) {
				case *ir.AssignStmt:
					dst.Y = project(values[0])
					if s, ok := dst.Y.(*ir.SliceExpr); ok {
						bindViewBases(fn, s, &body)
					}
					body.Append(dst)
				case *ir.AssignListStmt:
					if declaredBindings(fn, dst, assignmentName) {
						replace(dst.Rhs)
						body.Append(splitDecls(dst)...)
						continue
					}
					decls, _ := assignmentDecls(fn, dst)
					replace(dst.Rhs)
					for i, v := range dst.Rhs {
						if placed.Has(dst.Lhs[i].(*ir.Name)) {
							continue
						}
						as := ir.NewAssignStmt(pos, nil, v)
						dst.Rhs[i] = bindOwnerSlot(fn, as, v.Type())
						body.Append(typecheck.Stmt(as))
					}
					for i, lhs := range dst.Lhs {
						x := lhs.(*ir.Name)
						if placed.Has(x) {
							continue
						}
						as := ir.NewAssignStmt(pos, x, dst.Rhs[i])
						if d := decls[x]; d != nil {
							as.Def, x.Defn = true, as
							as.PtrInit().Append(d)
						}
						body.Append(typecheck.Stmt(as))
					}
				case *ir.ReturnStmt:
					replace(dst.Results)
					body.Append(dst)
				case *ir.CallExpr:
					for _, v := range values {
						body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, ir.BlankNode, project(v))))
					}
				}
			}
		}
		return body
	}
	return append(inputs, emit(target.Body)...)
}

// Give each intermediate window its own borrowed header. Flattening
// the bounds into one expression could change which bound fails, or
// allow a high endpoint to exceed a three-index slice's capacity.
// The verifier has excluded effects and the projection is private.
func bindViewBases(fn *ir.Func, s *ir.SliceExpr, body *ir.Nodes) {
	bind := func(n ir.Node) *ir.Name {
		as := ir.NewAssignStmt(n.Pos(), nil, n)
		x := bindOwnerSlot(fn, as, n.Type())
		body.Append(typecheck.Stmt(as))
		return x
	}
	if base, ok := s.X.(*ir.SliceExpr); ok {
		bindViewBases(fn, base, body)
		s.X = bind(base)
	}
	// Capture calculated offsets once. Each reaching window then
	// has explicit coordinates that survive projection and auditing.
	for _, bound := range []*ir.Node{&s.Low, &s.High, &s.Max} {
		if _, ok := (*bound).(*ir.BinaryExpr); ok {
			*bound = bind(*bound)
		}
	}
}

// An implicit &x used only by the expanded calls no longer takes the
// address of x. Recheck the remaining body, including hidden operands,
// before making the local eligible for field splitting.
func checkRecordAddresses(fn *ir.Func, candidates ir.NameSet) {
	if len(candidates) == 0 {
		return
	}
	var check func(ir.Node) bool
	check = func(n ir.Node) bool {
		// A capture can retain the address in a different body.
		// An unrelated closure need not disqualify the whole frame.
		if lit, ok := n.(*ir.ClosureExpr); ok {
			for _, v := range lit.Func.ClosureVars {
				delete(candidates, v.Canonical())
			}
		}
		if a, ok := n.(*ir.AddrExpr); ok && a.Op() == ir.OADDR {
			if x, ok := ir.OuterValue(a.X).(*ir.Name); ok {
				delete(candidates, x)
			}
		}
		return len(candidates) == 0 || ir.DoChildrenWithHidden(n, check)
	}
	check(fn)
	for x := range candidates {
		x.SetAddrtaken(false)
	}
}

// Snapshot every input before committing any field write. A tuple
// producer must remain one call, with the original result temporaries.
func bindRecordInputs(fn, target *ir.Func, call *ir.CallExpr, resolve func(ir.Node) *ir.Name, locals map[*ir.Name]ir.Node, body *ir.Nodes) bool {
	params, args := target.Type().RecvParams(), call.Args
	// Resolve all pointers before emitting any snapshots. The expression
	// must identify storage without evaluating a call or an initializer.
	var records int
	for i, arg := range args {
		p := params[i]
		if !types.Identical(arg.Type(), p.Type) {
			return false
		}
		if p.Type.IsPtr() {
			if len(arg.Init()) != 0 {
				return false
			}
			x := resolve(arg)
			if x == nil {
				return false
			}
			locals[p.Nname.(*ir.Name)] = x
			records++
		}
	}
	if len(args) == records {
		return true
	}
	// A tuple producer supplies every explicit argument. Only the
	// implicit receiver can precede it.
	if inner := resultCallInit(args[1]); records == 1 && params[0].Type.IsPtr() && inner != nil {
		params, args := params[1:], args[1:]
		if !inner.Def || len(inner.Rhs) != 1 {
			return false
		}
		producer, _ := inner.Rhs[0].(*ir.CallExpr)
		if !directErrorCall(producer) || !verifiedResultTemps(fn, producer.Fun.Type(), inner, args) {
			return false
		}
		as := ir.NewAssignListStmt(call.Pos(), ir.OAS2, nil, args)
		as.Def = true
		for _, param := range params {
			slot := declareOwnerSlot(fn, as, param.Type)
			locals[param.Nname.(*ir.Name)] = slot
			as.Lhs.Append(slot)
		}
		body.Append(typecheck.Stmt(as))
		return true
	}
	if !canSnapshotInputs(params, args, true) {
		return false
	}
	for i, arg := range args {
		if params[i].Type.IsPtr() {
			continue
		}
		name := params[i].Nname.(*ir.Name)
		// Keep a forwarded header visible to the ordinary loan checker.
		// Snapshot it at the call, even if a guard skips the dispatch.
		// Only the static conversion moves to each synchronous use.
		if conv, ok := arg.(*ir.ConvExpr); ok && name.Type().IsEmptyInterface() &&
			(view(conv.X.Type()) || conv.X.Type().IsString()) && concreteArgument(conv, name.Type(), true) != nil {
			as := ir.NewAssignStmt(arg.Pos(), nil, conv.X)
			box := ir.Copy(conv).(*ir.ConvExpr)
			box.X = bindOwnerSlot(fn, as, conv.X.Type())
			locals[name] = box
			body.Append(typecheck.Stmt(as))
			continue
		}
		as := ir.NewAssignStmt(arg.Pos(), nil, arg)
		locals[name] = bindOwnerSlot(fn, as, arg.Type())
		body.Append(typecheck.Stmt(as))
	}
	return true
}

// With record parameters, their addresses have already been resolved.
// In a constructor every operand, including a pointer, is a value.
func canSnapshotInputs(params []*types.Field, args ir.Nodes, records bool) bool {
	return canSnapshotBefore(params, args, records, false)
}

func canSnapshotBefore(params []*types.Field, args ir.Nodes, records, effect bool) bool {
	// Go may evaluate an earlier ordinary read after a later call.
	// Split only when that read cannot observe the distinction.
	for i := len(args) - 1; i >= 0; i-- {
		if records && params[i].Type.IsPtr() {
			continue
		}
		arg := args[i]
		if len(arg.Init()) != 0 {
			return false
		}
		if effect && !stableRecordInput(arg) {
			reject(arg, "cannot snapshot a record argument before later effects, evaluate the arguments into locals first")
			return false
		}
		// A direct read from a resolved record cannot observe an
		// intervening write during argument binding.
		if field, ok := arg.(*ir.SelectorExpr); records && ok && field.Op() == ir.ODOTPTR && field.Prealloc == nil && slices.Contains(args, field.X) {
			continue
		}
		effect = effect || staticinit.AnySideEffects(arg)
	}
	return true
}

// Non-trapping integer arithmetic on stable inputs does not move any
// reads across a later call. Preserve evaluation order within the tree.
func stableRecordInput(n ir.Node) bool {
	if len(n.Init()) != 0 {
		return false
	}
	if b, ok := n.(*ir.BinaryExpr); ok && b.Type().IsInteger() && b.RType == nil && nonTrappingArithmetic(b.Op()) {
		return stableRecordInput(b.X) && stableRecordInput(b.Y)
	}
	if conv, ok := n.(*ir.ConvExpr); ok && conv.Op() == ir.OCONVIFACE {
		return stableRecordInput(conv.X)
	}
	return stableInput(n) || ir.IsNil(n)
}

func recordProjector(call *ir.CallExpr, locals map[*ir.Name]ir.Node) func(ir.Node) ir.Node {
	pos := call.Pos()
	var project func(ir.Node) ir.Node
	project = func(n ir.Node) ir.Node {
		switch n.(type) {
		case *ir.BinaryExpr, *ir.UnaryExpr, *ir.LogicalExpr, *ir.CallExpr, *ir.SliceExpr, *ir.IndexExpr, *ir.ConvExpr, *ir.MakeExpr:
			expr := ir.Copy(n)
			ir.EditChildren(expr, project)
			if call, ok := expr.(*ir.CallExpr); ok {
				recordTemplateCall(typecheck.Target, call)
			}
			return expr
		}
		if s, ok := n.(*ir.SelectorExpr); ok {
			if s.Op() == ir.ODOTINTER {
				sel := ir.Copy(s).(*ir.SelectorExpr)
				sel.X = project(s.X)
				return sel
			}
			// The verifier permits only a direct field of a bound record.
			// Reusing the same actual for two formals preserves aliasing.
			root := s.X.(*ir.Name)
			field := slices.Index(root.Type().Elem().Fields(), s.Selection)
			return typecheck.DotField(pos, locals[root], field)
		}
		if v, ok := n.(*ir.Name); ok && locals[v] != nil {
			if box, ok := locals[v].(*ir.ConvExpr); ok {
				return ir.Copy(box)
			}
			return locals[v]
		}
		return n
	}
	return project
}
