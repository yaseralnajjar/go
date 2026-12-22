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
	name    *ir.Name
	index   int
	slots   []*ir.Name // in order of first assignment
	tag     *ir.Name
	methods map[*types.Sym]*ir.Func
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

// interfaceInit identifies the concrete value stored at the declaration.
// Later assignments are checked separately before a slot can be passed.
func interfaceInit(name *ir.Name) ir.Node {
	if name == nil || name.Class != ir.PAUTO || name.IsClosureVar() || name.AutoTemp() || name.Addrtaken() || !name.Type().IsInterface() {
		return nil
	}
	as, ok := name.Defn.(*ir.AssignStmt)
	if !ok || !as.Def || as.X != name {
		return nil
	}
	return interfaceSource(as.Y, name.Type())
}

// lowerLocalInterfaces replaces nonescaping interface bindings with private
// typed slots. The ordinary ownership pass then checks every receiver,
// argument, assignment and concrete method, including the new dispatchers.
func lowerLocalInterfaces(fn *ir.Func, traps map[*ir.Func]ir.Node, errorResults bool) {
	// Imported instantiations and their nested literals can share a linker
	// identity across compilation units even when their signatures are scalar.
	if fn.Type().HasShape() || fn.Dupok() || fn.IsClosure() {
		return
	}
	locals := make(map[*ir.Name]*interfaceLocal)
	for i, name := range fn.Dcl {
		if name.Curfn != fn || !name.Type().IsInterface() || !localInterfaceType(name.Type(), errorResults) {
			continue
		}
		if src := interfaceInit(name); src != nil {
			v := &interfaceLocal{name: name, index: i}
			v.add(src.Type())
			locals[name] = v
		}
	}
	if len(locals) == 0 {
		return
	}
	ir.VisitList(fn.Body, func(n ir.Node) {
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			return
		}
		name, _ := as.X.(*ir.Name)
		v := locals[name]
		if v == nil {
			return
		}
		src := interfaceSource(as.Y, name.Type())
		if src == nil {
			reject(as, "interface assignment requires a supported concrete value")
			return
		}
		// A pointer binding is a normal local move or reborrow. Never
		// copy an inactive pointer into a tagged dispatcher.
		if as != name.Defn && (src.Type().IsPtr() || v.slots[0].Type().IsPtr()) {
			reject(as, "pointer interface requires a single definition")
			return
		}
		if v.slot(src.Type()) < 0 {
			if len(v.slots) == 4 {
				reject(as, "local interface has more than four concrete types")
				return
			}
			v.add(src.Type())
		}
	})
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		switch n := n.(type) {
		case *ir.GoDeferStmt:
			return n // the receiver must not be evaluated at a different call boundary
		case *ir.Decl:
			if v := locals[n.X]; v != nil {
				// The first slot inherits the source declaration. The remaining
				// private frame slots are initialized at the defining assignment.
				n.X = v.slots[0]
			}
		case *ir.AssignStmt:
			name, _ := n.X.(*ir.Name)
			if v := locals[name]; v != nil {
				result := v.assign(n)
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
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(n *ir.Name) bool { return locals[n] != nil })
}

func (v *interfaceLocal) assign(as *ir.AssignStmt) ir.Node {
	src := interfaceSource(as.Y, v.name.Type())
	if src == nil {
		return as
	} // already diagnosed while collecting receiver types
	i := v.slot(src.Type())
	if i < 0 {
		return as
	}
	as.X, as.Y = v.slots[i], src
	def := as == v.name.Defn
	if def {
		v.slots[i].Defn = as
	}
	if v.tag == nil {
		return as
	}
	pos := as.Pos()
	list := ir.TakeInit(as)
	if def {
		// Every slot is copied into the dispatcher, including inactive ones.
		for _, slot := range v.slots {
			list.Append(typecheck.Stmt(ir.NewAssignStmt(pos, slot, ir.NewZero(pos, slot.Type()))))
		}
		list.Append(typecheck.Stmt(ir.NewAssignStmt(pos, v.tag, ir.NewInt(pos, 0))))
	}
	list.Append(as, typecheck.Stmt(ir.NewAssignStmt(pos, v.tag, ir.NewInt(pos, int64(i+1)))))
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
	if v := singletonValue(n); v != nil && types.Identical(n.Type(), iface) {
		return v
	}
	conv, ok := n.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVIFACE || !types.Identical(conv.Type(), iface) ||
		len(conv.Init()) != 0 || conv.ElemRType != nil || conv.ElemElemRType != nil {
		return nil
	}
	t := conv.X.Type()
	base := t
	if pointer(t) || immediate && borrowedRecord(t) {
		base = t.Elem()
		if base.Size() == 0 {
			return nil
		}
		switch x := conv.X.(type) {
		case *ir.Name:
			if x.IsClosureVar() || x.AutoTemp() || x.Addrtaken() || x.Class != ir.PAUTO && x.Class != ir.PPARAM {
				return nil
			}
		case *ir.AddrExpr:
			if immediate && borrowedPointer(x) != nil {
				break
			}
			// Specialization passes the original address expression to
			// the ordinary direct-call loan and alias checks. A stored
			// interface could outlive the slot.
			slot, ok := x.X.(*ir.Name)
			if !immediate || x.Op() != ir.OADDR || len(x.Init()) != 0 || !ok || slot.Class != ir.PAUTO || slot.AutoTemp() || slot.IsClosureVar() || !scalar(base) && !smallAggregate(base) && !builderType(base) {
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
	} else if view(t) || t.IsString() {
		// Specialization removes the box before loan analysis. Keep the
		// original header visible to that analysis. Saving it in a local
		// interface would require tracking the backing owner per slot.
		x, ok := conv.X.(*ir.Name)
		if !immediate || !ok || len(x.Init()) != 0 || x.Addrtaken() || x.AutoTemp() || x.IsClosureVar() || x.Class != ir.PAUTO && x.Class != ir.PPARAM {
			return nil
		}
	} else if !wordValue(t) && !smallAggregate(t) {
		return nil
	}
	if base.Sym() == nil || base.HasShape() || base.IsFullyInstantiated() {
		return nil
	}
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
