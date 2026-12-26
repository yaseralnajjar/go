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
	"cmd/internal/src"
)

// A private strings.Builder or bytes.Buffer owns exactly one byte slice.
// The type selects a template, never an effect. Verify the typed body
// in both the defining package and the package that uses it.
func builderType(t *types.Type) bool {
	if !t.IsStruct() || t.Sym() == nil || t.NumFields() != 1 {
		return false
	}
	sym := t.Sym()
	if !(sym.Pkg.Path == "strings" && sym.Name == "Builder" || sym.Pkg.Path == "bytes" && sym.Name == "Buffer") {
		return false
	}
	return types.Identical(t.Field(0).Type, types.NewSlice(types.ByteType))
}

func builderMethod(fn *ir.Func) bool {
	sig := fn.Type()
	r := sig.Recv()
	return r != nil && r.Type.IsPtr() && builderType(r.Type.Elem()) && !sig.HasShape() && !sig.IsVariadic() &&
		fn.Sym().Linkname == "" && fn.Pragma&^ir.Noinline == 0 && !ir.IsIntrinsicSym(fn.Sym())
}

func builderOperation(fn *ir.Func) ir.Op {
	if !concreteDeclaration(fn) {
		return ir.OXXX
	}
	sig := fn.Type()
	params := sig.RecvParams()
	if len(params) == 0 || params[0].Nname == nil || !params[0].Type.IsPtr() || !builderType(params[0].Type.Elem()) {
		return ir.OXXX
	}
	buf := func(n ir.Node) bool {
		sel, ok := n.(*ir.SelectorExpr)
		return ok && sel.Op() == ir.ODOTPTR && len(sel.Init()) == 0 && sel.X == params[0].Nname && sel.Selection == params[0].Type.Elem().Field(0)
	}
	if len(params) == 1 && len(fn.Body) == 1 && sig.NumResults() == 0 {
		if as, ok := fn.Body[0].(*ir.AssignStmt); ok && !as.Def && len(as.Init()) == 0 && buf(as.X) {
			if base := resetBase(as.Y); base != nil && buf(base) {
				return ir.OSLICE
			}
		}
	}
	if len(params) == 1 && len(fn.Body) == 1 && sig.NumResults() == 1 {
		switch result := singleReturn(fn.Body[0]).(type) {
		case *ir.SelectorExpr:
			if buf(result) {
				return ir.ODOTPTR
			}
		case *ir.ConvExpr:
			if result.Op() == ir.OBYTES2STR && buf(result.X) && result.Type() == types.Types[types.TSTRING] {
				return ir.OBYTES2STR
			}
		case *ir.UnaryExpr:
			if result.Op() == ir.OLEN && buf(result.X) {
				return ir.OLEN
			}
		}
	}
	if len(params) == 2 && params[1].Type == types.Types[types.TINT] && params[1].Nname != nil && sig.NumResults() == 0 &&
		len(fn.Body) == 1 {
		if m := sliceReservation(fn.Body[0], buf); m != nil && m.Len == params[1].Nname {
			return ir.OMAKESLICE
		}
	}
	if len(params) != 2 || params[1].Nname == nil || !errorSignature(sig) {
		return ir.OXXX
	}
	if len(fn.Body) == 3 && sig.NumResults() == 2 && runeWrite(fn, buf, params[1].Nname) {
		return ir.OCALLFUNC
	}
	if len(fn.Body) != 2 {
		return ir.OXXX
	}
	as, ok := fn.Body[0].(*ir.AssignStmt)
	ret, returns := fn.Body[1].(*ir.ReturnStmt)
	if !ok || as.Def || len(as.Init()) != 0 || !buf(as.X) || !returns || len(ret.Init()) != 0 || len(ret.Results) != sig.NumResults() {
		return ir.OXXX
	}
	app, ok := as.Y.(*ir.CallExpr)
	if !ok || app.Op() != ir.OAPPEND || len(app.Init()) != 0 || len(app.Args) != 2 || !buf(app.Args[0]) || app.Args[1] != params[1].Nname {
		return ir.OXXX
	}
	last := ret.Results[len(ret.Results)-1]
	if !ir.IsNil(last) || len(last.Init()) != 0 {
		return ir.OXXX
	}
	if app.IsDDD {
		if len(ret.Results) != 2 {
			return ir.OXXX
		}
		n, ok := ret.Results[0].(*ir.UnaryExpr)
		if !ok || n.Op() != ir.OLEN || n.X != params[1].Nname || len(n.Init()) != 0 {
			return ir.OXXX
		}
	} else if len(ret.Results) != 1 {
		return ir.OXXX
	}
	return ir.OAPPEND
}

// The rune encoder is a checked append writer. Keep the call itself,
// including its handling of invalid code points. Check the saved length
// and the two result expressions before replacing their computation.
func runeWrite(fn *ir.Func, buf func(ir.Node) bool, arg types.Object) bool {
	length := func(v ir.Node) bool {
		n, ok := v.(*ir.UnaryExpr)
		return ok && n.Op() == ir.OLEN && len(n.Init()) == 0 && buf(n.X)
	}
	save, ok := fn.Body[0].(*ir.AssignStmt)
	if !ok || !save.Def || len(save.Init()) != 1 || !length(save.Y) {
		return false
	}
	n, ok := save.X.(*ir.Name)
	d, decl := save.Init()[0].(*ir.Decl)
	if !ok || !decl || d.X != n || n.Curfn != fn || n.Defn != save || n.Addrtaken() {
		return false
	}
	write, ok := fn.Body[1].(*ir.AssignStmt)
	if !ok || write.Def || len(write.Init()) != 0 || !buf(write.X) {
		return false
	}
	target := directTarget(write.Y)
	if target == nil || target.Sym().Pkg.Path != "unicode/utf8" || target.Sym().Name != "AppendRune" {
		return false
	}
	call := write.Y.(*ir.CallExpr)
	if len(call.Args) != 2 || !buf(call.Args[0]) || call.Args[1] != arg || call.GoDefer || call.IsDDD || len(call.Init()) != 0 {
		return false
	}
	ret, ok := fn.Body[2].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 2 || !ir.IsNil(ret.Results[1]) || len(ret.Results[1].Init()) != 0 {
		return false
	}
	diff, ok := ret.Results[0].(*ir.BinaryExpr)
	return ok && diff.Op() == ir.OSUB && len(diff.Init()) == 0 && length(diff.X) && diff.Y == n
}

type builderPlan struct {
	op      ir.Op
	encoder *ir.CallExpr // checked append writer in the original method
}

// A template may refer to an encoder the caller never imported. Keep
// the identity of each emitted call and its target. This grants no other
// access to the encoder's package or to its unchecked declarations.
type builderCalls map[*ir.CallExpr]*ir.Func

func (calls builderCalls) valid(call *ir.CallExpr, fn *ir.Func) bool {
	if fn == nil || calls[call] != fn || directTarget(call) != fn {
		return false
	}
	fact := typecheck.Target.OwnershipSummaries[fn]
	return fact.AppendWriter && validAppendWriter(fn, fact, true)
}

func lowerBuilders(pkg *ir.Package, privateCaps map[*ir.Name]bool, read func(*ir.Package, *ir.Func) *ir.Func) builderCalls {
	users := builderDelegates(pkg, read)
	var plans map[*ir.Func]builderPlan
	var calls builderCalls
	for fn, original := range pkg.OwnershipMethodOrigins {
		if !builderMethod(original) {
			continue
		}
		op := builderOperation(fn)
		if op == ir.OXXX {
			reject(fn, "invalid builder operation")
			return nil
		}
		if plans == nil {
			plans = make(map[*ir.Func]builderPlan)
		}
		plan := builderPlan{op: op}
		if op == ir.OCALLFUNC {
			if calls == nil {
				calls = make(builderCalls)
			}
			plan.encoder = fn.Body[1].(*ir.AssignStmt).Y.(*ir.CallExpr)
			target := directTarget(plan.encoder)
			fact := pkg.OwnershipSummaries[target]
			if !fact.AppendWriter || !validAppendWriter(target, fact, false) {
				reject(fn, "builder requires a verified append writer")
				return nil
			}
		}
		plans[fn] = plan
	}
	// Even when the executable never calls a write, an address
	// passed through an interface must still pass the local-use check.
	if len(plans) == 0 && base.Ctxt.Pkgpath != "main" {
		return nil
	}
	forwardBuilderWrites(plans, users)
	expandBuilderFrames(pkg, plans)
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		if plans[fn].op == ir.OXXX {
			return false
		}
		markTemplate(pkg, fn)
		fn.Body = nil
		return true
	})
	// A recovering defer can observe a partial store. Preserve the
	// original capture mode before splitting parallel assignments.
	var captures map[*ir.Name]bool
	if len(plans) != 0 {
		captures = assignmentCaptures(pkg.Funcs)
	}
	for _, fn := range pkg.Funcs {
		if concreteBody(fn) {
			ir.WithFunc(fn, func() {
				s := storePlanner{fn: fn, captures: captures}
				s.lowerBuilderLocals(plans, calls, privateCaps)
			})
		}
	}
	return calls
}

// A builder has one slice slot. A local pointer can name the same
// slot, but cannot introduce a second owner or a separate drop.
type builderSlots map[*ir.Name]*ir.Name

func (slots builderSlots) receiver(n ir.Node) *ir.Name {
	if n == nil || len(n.Init()) != 0 || !n.Type().IsPtr() {
		return nil
	}
	if addr, ok := n.(*ir.AddrExpr); ok && addr.Op() == ir.OADDR && addr.Prealloc == nil {
		n = addr.X
	}
	x, _ := n.(*ir.Name)
	return slots[x]
}

// Only the type form of new and an empty literal create a fresh
// zero value. In particular new(expr) may copy a nonempty builder.
func freshBuilder(n ir.Node) bool {
	if n == nil || len(n.Init()) != 0 {
		return false
	}
	switch v := n.(type) {
	case *ir.UnaryExpr:
		return v.Op() == ir.ONEW && v.X.Op() == ir.OTYPE && len(v.X.Init()) == 0
	case *ir.AddrExpr:
		lit, ok := v.X.(*ir.CompLitExpr)
		return v.Op() == ir.OPTRLIT && v.Prealloc == nil && ok && lit.Op() == ir.OSTRUCTLIT &&
			len(lit.Init()) == 0 && len(lit.List) == 0 && lit.RType == nil && lit.Prealloc == nil
	}
	return false
}

// Local declarations precede their uses. Resolve each immutable
// pointer directly to its original slot, including copies of pointers.
// Every remaining use must be a checked receiver. The final walk also
// checks hidden operands and closure captures.
func localBuilders(fn *ir.Func) builderSlots {
	var slots builderSlots
	var oracle *ir.ReassignOracle
	for _, x := range fn.Dcl {
		if x.Class != ir.PAUTO || x.Curfn != fn || x.AutoTemp() || x.IsClosureVar() {
			continue
		}
		t := x.Type()
		if t.IsPtr() && builderType(t.Elem()) {
			as, ok := x.Defn.(*ir.AssignStmt)
			if !ok || !as.Def || as.X != x || x.Addrtaken() || !recordDecl(as, x) || as.Y == nil || !types.IdenticalStrict(as.Y.Type(), t) {
				continue
			}
			if oracle == nil {
				oracle = new(ir.ReassignOracle)
				oracle.Init(fn)
			}
			if oracle.Reassigned(x) {
				continue
			}
			if slot := slots.receiver(as.Y); slot != nil {
				slots[x] = slot
				continue
			}
			if !freshBuilder(as.Y) {
				continue
			}
			t = t.Elem()
		} else if x.Defn != nil || !builderType(t) {
			continue
		}
		if slots == nil {
			slots = make(builderSlots)
		}
		slots[x] = fn.NewLocal(x.Pos(), typecheck.LookupNum(".builder", len(fn.Dcl)), t.Field(0).Type)
	}
	return slots
}

func (s *storePlanner) lowerBuilderLocals(plans map[*ir.Func]builderPlan, calls builderCalls, privateCaps map[*ir.Name]bool) {
	fn := s.fn
	slots := localBuilders(fn)
	if len(slots) == 0 {
		return
	}
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		if branch, ok := stmt.(*ir.IfStmt); ok && len(branch.Init()) == 1 {
			if init := s.builderResults(branch.Init()[0], plans, slots); len(init) > 0 {
				branch.SetInit(nil)
				// Preserve the implicit scope of the initializer, including
				// cleanup of any snapshots after the selected branch.
				return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(branch.Pos(), append(init, branch)))}
			}
		}
		return s.builderResults(stmt, plans, slots)
	})
	// A view exposed anywhere in the function may observe changes
	// to spare capacity, including on an earlier loop iteration.
	ir.VisitList(fn.Body, func(n ir.Node) {
		if call, ok := n.(*ir.CallExpr); ok && plans[directTarget(call)].op == ir.ODOTPTR && len(call.Args) != 0 {
			if b := slots.receiver(call.Args[0]); b != nil {
				privateCaps[b] = true
			}
		}
	})
	var edit func(ir.Node, ir.Node) ir.Node
	edit = func(n, parent ir.Node) ir.Node {
		child := func(v ir.Node) ir.Node { return edit(v, n) }
		switch v := n.(type) {
		case *ir.Name:
			if slots[v.Canonical()] != nil {
				reject(n, "builder requires a direct method call on a private local")
			}
			return n
		case *ir.ClosureExpr:
			for _, x := range v.Func.ClosureVars {
				if slots[x.Canonical()] != nil {
					reject(n, "builder cannot be captured by a closure")
				}
			}
		case *ir.Decl:
			if b := slots[v.X]; b != nil {
				v.X = b
				return n
			}
		case *ir.AssignStmt:
			if x, ok := v.X.(*ir.Name); ok && slots[x] != nil {
				switch {
				case x.Type().IsPtr() && x.Defn == v:
					if slots.receiver(v.Y) != nil {
						return typecheck.Stmt(ir.NewBlockStmt(v.Pos(), nil))
					}
					// Keep the declaration and zero its slot at the allocation site.
					v.X, v.Y, v.Def = slots[x], nil, false
				case !x.Type().IsPtr() && v.Y == nil:
					v.X = slots[x]
				}
			}
		case *ir.CallExpr:
			plan := plans[directTarget(v)]
			op := plan.op
			if op == ir.OXXX {
				break
			}
			if len(v.Args) == 0 || len(v.Init()) != 0 || v.GoDefer || v.IsDDD || v.DeferAt != nil || len(v.KeepAlive) != 0 {
				reject(v, "builder requires a direct call")
				return n
			}
			b := slots.receiver(v.Args[0])
			if b == nil {
				reject(v, "builder requires a zero-value local")
				return n
			}
			pos := v.Pos()
			if !builderWrite(op) && op != ir.OMAKESLICE && len(v.Args) != 1 {
				reject(n, "invalid builder argument count")
				return n
			}
			if (op == ir.OLEN || op == ir.OBYTES2STR || op == ir.ODOTPTR) && statementSlot(parent, n) != nil {
				// A private receiver is always non-nil and no query
				// has any effect when its result is discarded.
				return typecheck.Stmt(ir.NewBlockStmt(pos, nil))
			}
			switch op {
			case ir.OMAKESLICE:
				if len(v.Args) != 2 || statementSlot(parent, n) == nil {
					reject(v, "builder reservation requires a standalone call")
					return n
				}
				return reserveBuilder(fn, pos, b, child(v.Args[1]), !privateCaps[b])
			case ir.OSLICE:
				if statementSlot(parent, n) == nil {
					reject(n, "builder reset requires a standalone statement")
					return n
				}
				prefix := ir.NewSliceExpr(pos, ir.OSLICE, b, nil, ir.NewInt(pos, 0), nil)
				return typecheck.Stmt(ir.NewAssignStmt(pos, b, prefix))
			case ir.OLEN:
				return typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, b))
			case ir.ODOTPTR:
				// Bytes copies the header. Borrow checking tracks the
				// shared array, and aliases must hide spare capacity.
				return b
			case ir.OBYTES2STR:
				return typecheck.Conv(b, types.Types[types.TSTRING])
			case ir.OAPPEND, ir.OCALLFUNC:
				if len(v.Args) != 2 || statementSlot(parent, n) == nil {
					reject(n, "builder write requires a statement or assignment to private local results")
					return n
				}
				arg := child(v.Args[1])
				if op == ir.OCALLFUNC {
					grow := ir.Copy(plan.encoder).(*ir.CallExpr)
					calls[grow] = directTarget(plan.encoder)
					grow.SetPos(pos)
					grow.Args = ir.Nodes{b, arg}
					return typecheck.Stmt(ir.NewAssignStmt(pos, b, grow))
				}
				grow := ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{b, arg})
				grow.IsDDD = arg.Type().IsSlice() || arg.Type().IsString()
				return typecheck.Stmt(ir.NewAssignStmt(pos, b, grow))
			}
		}
		ir.EditChildrenWithHidden(n, child)
		return n
	}
	for i, v := range fn.Body {
		fn.Body[i] = edit(v, fn)
	}
	// No definition or use of the original locals survives lowering.
	if base.Errors() == 0 {
		fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { return slots[x] != nil })
	}
}

func reserveBuilder(fn *ir.Func, pos src.XPos, b *ir.Name, arg ir.Node, private bool) ir.Node {
	var body ir.Nodes
	// Keep a checked count tied to its original definition. The
	// capacity test cannot change a private local between reads.
	x, named := arg.(*ir.Name)
	if bound(arg, -1) < 0 && (!named || x.Addrtaken() || x.IsClosureVar() || x.Curfn != fn) {
		save := ir.NewAssignStmt(pos, nil, arg)
		arg = bindOwnerSlot(fn, save, types.Types[types.TINT])
		body.Append(save)
	}
	zeros := ir.NewMakeExpr(pos, ir.OMAKESLICE, arg, nil)
	zeros.SetType(b.Type())
	zeros.SetTypecheck(1)
	grow := ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{b, zeros})
	grow.IsDDD = true
	cut := ir.NewSliceExpr(pos, ir.OSLICE, grow, nil, ir.NewUnaryExpr(pos, ir.OLEN, b), nil)
	var reserve ir.Node = ir.NewAssignStmt(pos, b, cut)
	if private {
		// With no views, writes to unused bytes cannot be observed.
		// Compare unsigned so a negative count reaches the size guard.
		spare := typecheck.Expr(ir.NewBinaryExpr(pos, ir.OSUB, storageCap(b), ir.NewUnaryExpr(pos, ir.OLEN, b)))
		word := types.Types[types.TUINT]
		need := ir.NewBinaryExpr(pos, ir.OGT, typecheck.Conv(arg, word), typecheck.Conv(spare, word))
		reserve = ir.NewIfStmt(pos, need, ir.Nodes{reserve}, nil)
	}
	body.Append(reserve)
	return typecheck.Stmt(ir.NewBlockStmt(pos, body))
}

func builderWrite(op ir.Op) bool { return op == ir.OCALLFUNC || op == ir.OAPPEND }

func privateBuilderResult(fn *ir.Func, x *ir.Name, t *types.Type) bool {
	return ir.IsBlank(x) || x.Class == ir.PAUTO && x.Curfn == fn &&
		!x.Addrtaken() && !x.IsClosureVar() && types.Identical(x.Type(), t)
}

// String creates a snapshot. Bytes borrows the backing array.
// Both need a declaration at the call site to track their lifetime.
func builderBinding(op ir.Op) bool { return op == ir.OBYTES2STR || op == ir.ODOTPTR }

// In a parallel assignment each write has its own position among the
// calls. In particular b.Len() must observe the writes to its left and
// none to its right. Only commit existing destinations once all calls
// return. A fresh snapshot or view can use its final slot immediately.
// Its name is out of scope throughout the right-hand side, and normal
// declaration lowering tracks the lifetime even on an exceptional exit.
func (s *storePlanner) parallelBuilderResults(as *ir.AssignListStmt, plans map[*ir.Func]builderPlan, slots builderSlots) ir.Nodes {
	fn := s.fn
	if !slices.ContainsFunc(as.Rhs, func(v ir.Node) bool {
		op := plans[directTarget(v)].op
		return builderWrite(op) || builderBinding(op)
	}) {
		return nil
	}
	plan, ok := s.newPlan(as)
	if !ok {
		return nil
	}
	var writes ir.AssignmentWrites
	type operand struct {
		op    ir.Op
		calls []*ir.Node
	}
	operands := make([]operand, len(as.Rhs))
	for i, v := range as.Rhs {
		x, ok := as.Lhs[i].(*ir.Name)
		if !ok || !privateBuilderResult(fn, x, v.Type()) {
			return nil
		}
		op := plans[directTarget(v)].op
		operands[i].op = op
		switch {
		case builderWrite(op):
			call := v.(*ir.CallExpr)
			if v.Type() != types.ErrorType || len(call.Args) != 2 || slots.receiver(call.Args[0]) == nil {
				return nil
			}
		case builderBinding(op):
			call := v.(*ir.CallExpr)
			if !ir.IsBlank(x) && plan.decls[x] == nil || len(call.Args) != 1 || slots.receiver(call.Args[0]) == nil {
				return nil
			}
		default:
			var order operandOrder
			if !scalar(v.Type()) || !order.collect(&as.Rhs[i]) {
				return nil
			}
			operands[i].calls = order.early
			plan.operand(i, &as.Rhs[i], order, s.affected(&writes, v))
		}
		s.record(&writes, as, x)
	}

	var body ir.Nodes
	for i, arg := range operands {
		switch {
		case builderWrite(arg.op):
			call := as.Rhs[i]
			body.Append(call)
			as.Rhs[i] = ir.NewNilExpr(call.Pos(), types.ErrorType)
		case builderBinding(arg.op):
			if ir.IsBlank(as.Lhs[i]) {
				body.Append(as.Rhs[i])
			} else {
				body = plan.store(fn, as, i, body)
			}
		default:
			body = stageSlots(fn, arg.calls, body)
		}
	}
	body = stageSlots(fn, plan.saved, body)
	for i, arg := range operands {
		if builderBinding(arg.op) || ir.IsBlank(as.Lhs[i]) && ir.IsNil(as.Rhs[i]) {
			continue
		}
		body = plan.store(fn, as, i, body)
	}
	return body
}

// A write always returns nil. Compute the count from the change in
// length so that arguments, including slice bounds, run exactly once.
// The receiver cannot be modified through another alias during the call.
func (s *storePlanner) builderResults(stmt ir.Node, plans map[*ir.Func]builderPlan, slots builderSlots) ir.Nodes {
	fn := s.fn
	var call *ir.CallExpr
	var lhs ir.Nodes
	switch as := stmt.(type) {
	case *ir.AssignStmt:
		call, _ = as.Y.(*ir.CallExpr)
		lhs = ir.Nodes{as.X}
	case *ir.AssignListStmt:
		if as.Op() != ir.OAS2 || len(as.Rhs) < 2 || len(as.Lhs) != len(as.Rhs) {
			return nil
		}
		inner := resultCallInit(as.Rhs[0])
		if inner == nil {
			return s.parallelBuilderResults(as, plans, slots)
		}
		if len(as.Rhs) != 2 || !inner.Def || len(inner.Rhs) != 1 {
			return nil
		}
		call, _ = inner.Rhs[0].(*ir.CallExpr)
		if call == nil || !builderWrite(plans[directTarget(call)].op) || !verifiedTemps(fn, call.Fun.Type().Results(), inner, as.Rhs) {
			return nil
		}
		lhs = as.Lhs
	default:
		return nil
	}
	if call == nil || !builderWrite(plans[directTarget(call)].op) || len(call.Args) != 2 || call.Fun.Type().NumResults() != len(lhs) {
		return nil
	}
	b := slots.receiver(call.Args[0])
	if b == nil {
		return nil
	}
	// Plain local destinations have no address computation to evaluate
	// before the call. Preserve existing bindings in mixed declarations
	// and commit all results only after the write succeeds.
	decls := stmt.Init()
	for i, v := range lhs {
		x, ok := v.(*ir.Name)
		if !ok || !privateBuilderResult(fn, x, call.Fun.Type().Result(i).Type) {
			return nil
		}
		if ir.IsBlank(x) {
			continue
		}
		if x.Defn != stmt {
			continue
		}
		if len(decls) == 0 {
			return nil
		}
		d, ok := decls[0].(*ir.Decl)
		if !ok || d.X != x || len(d.Init()) != 0 {
			return nil
		}
		decls = decls[1:]
	}
	if len(decls) != 0 {
		return nil
	}
	pos := stmt.Pos()
	var out ir.Nodes
	var before *ir.Name
	if len(lhs) == 2 && !ir.IsBlank(lhs[0]) {
		before = typecheck.TempAt(pos, fn, types.Types[types.TINT])
		out.Append(typecheck.Stmt(ir.NewAssignStmt(pos, before, ir.NewUnaryExpr(pos, ir.OLEN, b))))
	}
	out.Append(call)
	for i, v := range lhs {
		if ir.IsBlank(v) {
			continue
		}
		x := v.(*ir.Name)
		var rhs ir.Node = ir.NewNilExpr(pos, types.ErrorType)
		if i+1 < len(lhs) {
			rhs = ir.NewBinaryExpr(pos, ir.OSUB, ir.NewUnaryExpr(pos, ir.OLEN, b), before)
		}
		as := ir.NewAssignStmt(pos, x, rhs)
		if x.Defn == stmt {
			as.Def = true
			x.Defn = as
			as.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, x))
		}
		out.Append(typecheck.Stmt(as))
	}
	return out
}
