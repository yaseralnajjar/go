// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/reflectdata"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/obj"
	"slices"
	"strconv"
)

// A local interface stores the concrete values in typed slots. The tag is
// needed only when assignments to this binding use distinct receiver types.
type interfaceLocal struct {
	name      *ir.Name
	index     int
	slots     []*ir.Name // in order of first assignment
	tag       *ir.Name
	methods   map[*types.Sym]*ir.Func
	receivers receiverSet
}

func (v *interfaceLocal) slot(t *types.Type) int {
	return slices.IndexFunc(v.slots, func(n *ir.Name) bool { return types.Identical(n.Type(), t) })
}

func (v *interfaceLocal) add(t *types.Type) {
	fn := v.name.Curfn
	prefix := ".ownershipRecv" + strconv.Itoa(v.index) + "."
	v.slots = append(v.slots, fn.NewLocal(v.name.Pos(), typecheck.Lookup(prefix+strconv.Itoa(len(v.slots))), t))
	if len(v.slots) == 2 {
		v.tag = fn.NewLocal(v.name.Pos(), typecheck.LookupNum(".ownershipTag", v.index), types.Types[types.TUINT8])
		v.methods = make(map[*types.Sym]*ir.Func)
	}
}

// lowerLocalInterfaces replaces nonescaping interface bindings with private
// typed slots. The ordinary ownership pass then checks every receiver,
// argument, assignment and concrete method, including the new dispatchers.
func lowerLocalInterfaces(fn *ir.Func, traps map[*ir.Func]ir.Node, plan *ownerSlotPlan, receivers *syncMethods) {
	errorResults := receivers != nil
	// Imported instantiations and their nested literals can share a linker
	// identity across compilation units even when their signatures are scalar.
	if fn.Type().HasShape() || fn.Dupok() || fn.IsClosure() && !concreteCaller(fn) {
		return
	}
	locals := make(map[*ir.Name]*interfaceLocal)
	origins := make(receiverOrigins)
	var sets []*receiverSet
	for i, name := range fn.Dcl {
		if name.Curfn != fn || !name.Type().IsInterface() {
			continue
		}
		// Handle empty interfaces in the second pass, after publication
		// and interface argument specialization have consumed their inputs.
		if !localInterfaceType(name.Type(), errorResults) && (errorResults || !name.Type().IsEmptyInterface()) {
			// A synchronized receiver must be bound before checking
			// the lifetime of its owner, including void methods.
			if receivers == nil || len(receivers.loans) == 0 || !localInterfaceType(name.Type(), false) || !receivers.loanType(origins.lookup(name)) {
				continue
			}
		}
		if t := origins.lookup(name); t != nil {
			// The two passes remove declarations between them. Use disjoint
			// indices even if a later binding ends up at this same position.
			index := 2 * i
			if errorResults {
				index++
			}
			v := &interfaceLocal{name: name, index: index}
			v.receivers.types = []*types.Type{t}
			sets = append(sets, &v.receivers)
			locals[name] = v
		}
	}
	if len(locals) == 0 {
		return
	}
	// Build all constraints before changing a declaration. A source can
	// acquire another concrete type later in the body, even on a loop
	// backedge. A pointer, in contrast, must have a single definition.
	var invalid bool
	ir.VisitList(fn.Body, func(n ir.Node) {
		as, ok := n.(*ir.AssignStmt)
		if !ok || invalid {
			return
		}
		name, _ := as.X.(*ir.Name)
		v := locals[name]
		if v == nil || plan != nil && plan.drops.slot(as) == name {
			return
		}
		from, _ := as.Y.(*ir.Name)
		source := locals[from]
		var t *types.Type
		if source != nil && types.Identical(name.Type(), from.Type()) {
			source.receivers.copies = append(source.receivers.copies, &v.receivers)
			t = source.receivers.types[0]
		} else if src := interfaceSource(as.Y, name.Type()); src != nil {
			t = src.Type()
		} else {
			reject(as, "interface assignment requires a supported concrete value")
			invalid = true
			return
		}
		if as != name.Defn && (t.IsPtr() || v.receivers.types[0].IsPtr()) {
			reject(as, "pointer interface requires a single definition")
			invalid = true
			return
		}
		if !v.receivers.include(t) {
			reject(as, "local interface has more than four concrete types")
			invalid = true
		}
	})
	if invalid {
		return
	}
	if bad := resolveReceivers(sets); bad != nil {
		for _, name := range fn.Dcl {
			if v := locals[name]; v != nil && &v.receivers == bad {
				reject(name, "interface copies require a bounded set of value receivers")
				return
			}
		}
	}
	for _, name := range fn.Dcl {
		if v := locals[name]; v != nil {
			for _, t := range v.receivers.types {
				v.add(t)
			}
		}
	}
	var dead discardedLocals
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		switch n := n.(type) {
		case *ir.GoDeferStmt:
			return n // the receiver must not be evaluated at a different call boundary
		case *ir.SwitchStmt:
			if tag, ok := n.Tag.(*ir.TypeSwitchGuard); ok {
				x, _ := tag.X.(*ir.Name)
				if v := locals[x]; v != nil {
					v.selectCases(fn, n, tag, &dead)
				}
			}
		case *ir.AssignListStmt:
			if v := locals[assertionSource(n)]; v != nil {
				return v.assertion(n, &dead)
			}
		case *ir.TypeAssertExpr:
			x, _ := n.X.(*ir.Name)
			if v := locals[x]; v != nil && v.tag == nil && n.Op() == ir.ODOTTYPE && len(n.Init()) == 0 && n.ITab == nil && n.Descriptor == nil && !n.UseNilPanic &&
				packageField(n.Type()) && types.IdenticalStrict(n.Type(), v.slots[0].Type()) {
				return v.slots[0]
			}
		case *ir.Decl:
			if v := locals[n.X]; v != nil {
				// The first slot inherits the source declaration. The remaining
				// private frame slots are initialized at the defining assignment.
				n.X = v.slots[0]
			}
		case *ir.AssignStmt:
			name, _ := n.X.(*ir.Name)
			if v := locals[name]; v != nil {
				if plan != nil && plan.drops.slot(n) == name {
					// Preserve the identity of the checked retirement. A nil
					// assignment in the source can never reach this path.
					slot := v.slots[0]
					if v.tag != nil || !pointer(slot.Type()) {
						reject(n, "invalid stored receiver retirement")
						return n
					}
					n.X, n.Y = slot, ir.NewNilExpr(n.Pos(), slot.Type())
					plan.drops[n] = slot
					return n
				}
				from, _ := n.Y.(*ir.Name)
				result := v.assign(n, locals[from])
				ir.EditChildren(result, edit)
				return result
			}
		case *ir.CallExpr:
			// A specialized formal now has the exact type of the slot.
			// Pass the stored value, never re-evaluate its initializer.
			// A tagged binding stays visible to the rejection pass below.
			if target := directTarget(n); target != nil && target.Type().NumParams() == len(n.Args) {
				for i, a := range n.Args {
					name, _ := a.(*ir.Name)
					if v := locals[name]; v != nil && v.tag == nil && types.Identical(v.slots[0].Type(), target.Type().Param(i).Type) {
						n.Args[i] = v.slots[0]
					}
				}
			}
			if n.Op() == ir.OCALLFUNC && n.Fun.Op() == ir.OMETHEXPR && len(n.Args) != 0 {
				name, _ := n.Args[0].(*ir.Name)
				if v := locals[name]; v != nil && v.tag == nil && types.IdenticalStrict(v.slots[0].Type(), n.Fun.Type().Param(0).Type) {
					n.Args[0] = v.slots[0]
				}
			}
			if n.Op() == ir.OCALLINTER {
				sel := n.Fun.(*ir.SelectorExpr)
				name, _ := sel.X.(*ir.Name)
				if v := locals[name]; v != nil && len(sel.Init()) == 0 {
					v.call(n, sel, traps)
				}
			}
		}
		ir.EditChildren(n, edit)
		return n
	}
	for i, s := range fn.Body {
		fn.Body[i] = edit(s)
	}
	// Hidden runtime metadata and closure capture lists are not visited by
	// EditChildren. Reject any remaining occurrence before retiring the name.
	var check func(ir.Node) bool
	check = func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.Name:
			if locals[n] != nil {
				reject(n, "local interface may only be assigned or called directly")
				return true
			}
		case *ir.ClosureExpr:
			for _, v := range n.Func.ClosureVars {
				if locals[v.Canonical()] != nil {
					reject(n, "local interface cannot be captured")
					return true
				}
			}
		}
		return ir.DoChildrenWithHidden(n, check)
	}
	for _, n := range fn.Body {
		if check(n) {
			return
		}
	}
	dead.remove(fn)
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(n *ir.Name) bool { return locals[n] != nil })
}

// Copy the current receiver, never the expression that produced it.
// Tag numbers are local to each binding. The same type can have two
// different tags after a copy between independently initialized slots.
func (v *interfaceLocal) assign(as *ir.AssignStmt, from *interfaceLocal) ir.Node {
	pos := as.Pos()
	def := as == v.name.Defn
	var src ir.Node
	if from == nil {
		src = interfaceSource(as.Y, v.name.Type())
	} else if from.tag == nil {
		src = from.slots[0]
	}
	if v.tag == nil {
		as.X, as.Y = v.slots[0], src
		if def {
			v.slots[0].Defn = as
		}
		return as
	}
	list := ir.TakeInit(as)
	if def {
		// Every slot is copied into the dispatcher, including inactive ones.
		for _, slot := range v.slots {
			list.Append(typecheck.Stmt(ir.NewAssignStmt(pos, slot, ir.NewZero(pos, slot.Type()))))
		}
		list.Append(typecheck.Stmt(ir.NewAssignStmt(pos, v.tag, ir.NewInt(pos, 0))))
	}
	store := func(x ir.Node) ir.Nodes {
		i := v.slot(x.Type())
		return ir.Nodes{ir.NewAssignStmt(pos, v.slots[i], x), ir.NewAssignStmt(pos, v.tag, ir.NewInt(pos, int64(i+1)))}
	}
	if src != nil {
		list.Append(store(src)...)
	} else {
		for i, slot := range from.slots {
			cond := ir.NewBinaryExpr(pos, ir.OEQ, from.tag, ir.NewInt(pos, int64(i+1)))
			list.Append(ir.NewIfStmt(pos, cond, store(slot), nil))
		}
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, list))
}

func (v *interfaceLocal) call(call *ir.CallExpr, sel *ir.SelectorExpr, traps map[*ir.Func]ir.Node) {
	call.SetOp(ir.OCALLFUNC)
	if v.tag == nil {
		call.Fun = typecheck.NewMethodExpr(sel.Pos(), v.slots[0].Type(), sel.Selection.Sym)
		call.Args = append(ir.Nodes{v.slots[0]}, call.Args...)
		return
	}
	call.Fun = v.dispatch(sel, traps).Nname
	if call.Fun.Type().NumResults() > 1 {
		call.SetType(call.Fun.Type().ResultsTuple())
	}
	args := ir.Nodes{v.tag}
	for _, slot := range v.slots {
		args = append(args, slot)
	}
	call.Args = append(args, call.Args...)
}

// dispatch builds a direct call for each possible tag. Its value parameters
// preserve the enclosing expression's ordinary Go evaluation order.
func (v *interfaceLocal) dispatch(sel *ir.SelectorExpr, traps map[*ir.Func]ir.Node) *ir.Func {
	m := sel.Selection
	if fn := v.methods[m.Sym]; fn != nil {
		return fn
	}
	pos := sel.Pos()
	params := []*types.Field{types.NewField(pos, nil, v.tag.Type())}
	for _, slot := range v.slots {
		params = append(params, types.NewField(pos, nil, slot.Type()))
	}
	for _, p := range m.Type.Params() {
		params = append(params, types.NewField(pos, nil, p.Type))
	}
	var results []*types.Field
	for _, r := range m.Type.Results() {
		results = append(results, types.NewField(pos, nil, r.Type))
	}
	sym := typecheck.Lookup(".ownershipDispatch." + v.name.Curfn.Sym().Name + "." + m.Sym.Name + "." + strconv.Itoa(v.index))
	fn := ir.NewFunc(pos, pos, sym, types.NewSignature(nil, params, results))
	typecheck.DeclFunc(fn)
	defer typecheck.FinishFuncBody()
	v.methods[m.Sym] = fn
	var args ir.Nodes
	for _, n := range fn.Dcl[1+len(v.slots) : len(params)] {
		args = append(args, n)
	}
	for i, slot := range v.slots {
		cond := ir.NewBinaryExpr(pos, ir.OEQ, fn.Dcl[0], ir.NewInt(pos, int64(i+1)))
		target := typecheck.NewMethodExpr(pos, slot.Type(), m.Sym)
		call := typecheck.Call(pos, target, append(ir.Nodes{fn.Dcl[i+1]}, args...), false)
		var body ir.Nodes
		if len(results) == 0 {
			body = ir.Nodes{call, ir.NewReturnStmt(pos, nil)}
		} else {
			values := ir.Nodes{call}
			if len(results) > 1 {
				values = callValues(fn, call.(*ir.CallExpr))
			}
			body = ir.Nodes{ir.NewReturnStmt(pos, values)}
		}
		fn.Body = append(fn.Body, typecheck.Stmt(ir.NewIfStmt(pos, cond, body, nil)))
	}
	var zero ir.Nodes
	for _, r := range results {
		zero.Append(ir.NewZero(pos, r.Type))
	}
	fn.Body = append(fn.Body, typecheck.Stmt(ir.NewReturnStmt(pos, zero)))
	traps[fn] = typecheck.Call(pos, typecheck.LookupRuntime("ownershipFatal"), nil, false)
	return fn
}

func localInterfaceType(t *types.Type, errorResults bool) bool {
	if t.Sym() == nil || t.IsEmptyInterface() || t.HasShape() || t.IsFullyInstantiated() {
		return false
	}
	hasError := false
	for _, m := range t.AllMethods() {
		// An imported template retains the declaring package's method
		// symbol. Resolve it with that identity in the consumer as well.
		if m.Type.IsVariadic() || !types.IsExported(m.Sym.Name) && m.Sym.Pkg != types.LocalPkg && m.Sym.Pkg != t.Sym().Pkg {
			return false
		}
		// The dispatcher forwards a borrow synchronously. Its formal
		// inherits the writes of every possible concrete target.
		if errorSignature(m.Type) {
			hasError = true
		} else if !scalarResults(m.Type) || m.Type.NumResults() > 1 {
			return false
		}
		for _, p := range m.Type.Params() {
			if !copyValue(p.Type) && !view(p.Type) && !pointer(p.Type) {
				return false
			}
		}
	}
	return hasError == errorResults
}

func interfaceSource(n ir.Node, iface *types.Type) ir.Node {
	return concreteArgument(n, iface, false)
}

// Discard only the frontend's static conversion metadata for this exact pair
// of types. In particular, no dictionary load or initializer disappears.
func concreteArgument(n ir.Node, iface *types.Type, immediate bool) ir.Node {
	if v := singletonValue(n); v != nil && types.Identical(n.Type(), iface) && (!iface.IsEmptyInterface() || immediate) {
		return v
	}
	conv, ok := n.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVIFACE || !types.Identical(conv.Type(), iface) ||
		len(conv.Init()) != 0 || conv.ElemRType != nil || conv.ElemElemRType != nil {
		return nil
	}
	t := conv.X.Type()
	// A stored any may outlive the expression that produced it. Exclude
	// every reference and synchronization field, even in nested records.
	if iface.IsEmptyInterface() && !immediate && !packageField(t) {
		return nil
	}
	base := t
	if pointer(t) || borrowedRecord(t) {
		base = t.Elem()
		if base.Size() == 0 {
			return nil
		}
		switch x := conv.X.(type) {
		case *ir.Name:
			if x.IsClosureVar() || x.AutoTemp() || x.Addrtaken() || x.Class != ir.PAUTO && x.Class != ir.PPARAM && !(immediate && staticRecord(x)) {
				return nil
			}
		case *ir.AddrExpr:
			if borrowedPointer(x) != nil {
				break
			}
			// A stored address could outlive the slot. Only a private
			// builder can account for every alias through its own
			// lowering pass, including copies in interface fields.
			slot, ok := x.X.(*ir.Name)
			if !immediate && !builderType(base) || x.Op() != ir.OADDR || len(x.Init()) != 0 || !ok || slot.Class != ir.PAUTO || slot.AutoTemp() || slot.IsClosureVar() || !scalar(base) && !smallAggregate(base) && !builderType(base) {
				return nil
			}
			// The builder pass must be able to replace this exact slot
			// with its private slice and account for every use.
			if builderType(base) && (slot.Defn != nil || x.Prealloc != nil) {
				return nil
			}
		default:
			return nil
		}
	} else if view(t) || t.IsString() && !(iface.IsEmptyInterface() && conv.X.Op() == ir.OLITERAL) {
		// Specialization removes the box before loan analysis. Keep the
		// original header visible to that analysis. Saving it in a local
		// interface would require tracking the backing owner per slot.
		x, ok := conv.X.(*ir.Name)
		if !immediate || !ok || len(x.Init()) != 0 || x.Addrtaken() || x.AutoTemp() || x.IsClosureVar() || x.Class != ir.PAUTO && x.Class != ir.PPARAM {
			return nil
		}
	} else if !wordValue(t) && !smallAggregate(t) && !t.IsString() {
		return nil
	}
	if iface.IsEmptyInterface() {
		// A direct conversion to any carries a type descriptor in both
		// metadata fields. The original operand must survive specialization.
		if base.HasShape() || base.IsFullyInstantiated() {
			return nil
		}
		sym := reflectdata.TypeLinksym(t)
		if !staticAddr(conv.TypeWord, sym) || !staticAddr(conv.SrcRType, sym) {
			return nil
		}
		return conv.X
	}
	if base.Sym() == nil || base.HasShape() || base.IsFullyInstantiated() {
		return nil
	}
	return checkedInterfaceOperand(conv, t, iface)
}

func checkedInterfaceOperand(conv *ir.ConvExpr, t, iface *types.Type) ir.Node {
	if !staticAddr(conv.TypeWord, reflectdata.ITabLsym(t, iface)) ||
		!staticAddr(conv.SrcRType, reflectdata.TypeLinksym(t)) {
		return nil
	}
	return conv.X
}

// staticAddr checks a compiler-supplied symbol address with no extra evaluation.
func staticAddr(x ir.Node, sym *obj.LSym) bool {
	p, ok := x.(*ir.AddrExpr)
	if !ok || p.Op() != ir.OADDR || len(p.Init()) != 0 {
		return false
	}
	v, ok := p.X.(*ir.LinksymOffsetExpr)
	return ok && v.Offset_ == 0 && v.Linksym == sym && len(v.Init()) == 0
}
