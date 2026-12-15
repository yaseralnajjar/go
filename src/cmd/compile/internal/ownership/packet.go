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

// A channel with a uniform record constructor can carry the initial
// backing array inline. The queue, blocked send and cancellation paths
// then have exactly the usual single pointer obligation. On receipt the
// worker borrows that array until the end of the iteration. A later
// append owns just the storage acquired by growing past it.
type packetLayout struct {
	factory *ir.Func
	ptr     *types.Type
	array   *types.Field
	length  int64
}

func packetFactory(pkg *ir.Package, fn *ir.Func) *packetLayout {
	if fn.Sym().Pkg != types.LocalPkg && fn.Type().NumParams() != 0 {
		return nil
	}
	fact := pkg.OwnershipSummaries[fn]
	if fn.Sym().Pkg == types.LocalPkg {
		// Only a zeroed record with one constant make is safe to
		// substitute at the send site. The ordinary factory pass must
		// independently recover these dimensions before any view is used.
		field, m := recordConstructor(fn)
		if m == nil {
			return nil
		}
		length, capacity, ok := fixedDimensions(m)
		if !ok {
			return nil
		}
		fact = ir.OwnershipSummary{SliceField: field, SliceLen: uint64(length), SliceCap: uint64(capacity)}
	} else if fact.Result != fixedSliceResult || fact.SliceField == 0 {
		return nil
	}
	f := factoryField(fn, fact.SliceField)
	if f == nil {
		return nil
	}
	t := fn.Type().Result(0).Type.Elem()
	if t.Sym() == nil {
		return nil
	}
	var fields []*types.Field
	var array *types.Field
	for _, field := range t.Fields() {
		elem := field.Type
		if field == f {
			elem = types.NewArray(elem.Elem(), int64(fact.SliceCap))
			array = types.NewField(field.Pos, field.Sym, elem)
			fields = append(fields, array)
			continue
		}
		if !scalar(elem) || field.Embedded != 0 || field.Sym.IsBlank() {
			return nil
		}
		fields = append(fields, types.NewField(field.Pos, field.Sym, elem))
	}
	row := types.NewStruct(fields)
	if !validOwnedBytes(row.Size()) {
		return nil
	}
	return &packetLayout{fn, types.NewPtr(row), array, int64(fact.SliceLen)}
}

// Both ends see the constructor's length and capacity. Only the
// receiver can change the header. During construction the field may
// be borrowed, but the array itself must travel with the record.
func (layout *packetLayout) slice(pos src.XPos, owner *ir.Name) ir.Node {
	array := typecheck.Expr(ir.NewSelectorExpr(pos, ir.OXDOT, owner, layout.array.Sym))
	return typecheck.Expr(ir.NewSliceExpr(pos, ir.OSLICE, array, nil, ir.NewInt(pos, layout.length), nil))
}

// Reject any operation that could replace or take the address of
// the header. The ordinary checker proves the borrow at each use.
func packetBorrow(field *ir.SelectorExpr, parent ir.Node) bool {
	switch x := parent.(type) {
	case *ir.UnaryExpr:
		return x.Op() == ir.OLEN || x.Op() == ir.OCAP || x.Op() == ir.OCLEAR
	case *ir.BinaryExpr:
		return x.Op() == ir.OCOPY || (x.Op() == ir.OEQ || x.Op() == ir.ONE) && (ir.IsNil(x.X) || ir.IsNil(x.Y))
	case *ir.CallExpr:
		return x.Op() == ir.OCALLFUNC && !x.GoDefer && slices.Contains(x.Args, ir.Node(field))
	case *ir.RangeStmt:
		return x.X == field
	case *ir.SliceExpr:
		return x.X == field
	case *ir.AssignStmt:
		return x.Def && x.Y == field
	}
	return false
}

// Only the packet pass can certify a binding to the inline array.
// A sender borrows it until last use. The receiver starts with this
// array on each iteration and can acquire separate storage by growing.
type packetView struct {
	input  *packetInput // nil for a producer
	owner  *ir.Name
	layout *packetLayout
}

// A copied header grants access through capacity, even when its
// length is zero. The rest of the record stays available to its owner.
func (v packetView) loan() loan {
	f := v.layout.array
	return loan{root: v.owner, lo: f.Offset, hi: f.Offset + f.Type.Size()}
}

// A producer can bind a view in the same scope as a fresh record,
// including on every trip around a loop. Keep it out of the outer
// owner set: an enclosing variable cannot select this allocation.
func packetLoans(fn *ir.Func, packets map[*ir.AssignStmt]packetView, plans map[*ir.Name]*joinedLoan) map[*ir.Name]*joinedLoan {
	if len(packets) == 0 {
		return plans
	}
	for _, x := range fn.Dcl {
		as, _ := x.Defn.(*ir.AssignStmt)
		v, ok := packets[as]
		if !ok || v.owner.Curfn != fn || v.input != nil || recordLocal(fn, as) != x || !as.Def || !recordDecl(as, x) || !view(x.Type()) || !scalar(x.Type().Elem()) {
			continue
		}
		if plans == nil {
			plans = make(map[*ir.Name]*joinedLoan)
		}
		plans[x] = &joinedLoan{
			decl: as, packet: &v,
			sources: map[*ir.AssignStmt]loan{as: v.loan()},
			roots:   map[*ir.Name]bool{v.owner: true},
		}
	}
	return plans
}

func (v packetView) valid(s *ir.SliceExpr) bool {
	if s.Op() != ir.OSLICEARR || len(s.Init()) != 0 || s.Type() == nil || !s.Type().IsSlice() || s.Low != nil || s.Max != nil || s.High == nil || len(s.High.Init()) != 0 || bound(s.High, -1) != v.layout.length {
		return false
	}
	addr, ok := s.X.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 {
		return false
	}
	sel, ok := addr.X.(*ir.SelectorExpr)
	if !ok || sel.Op() != ir.ODOTPTR || len(sel.Init()) != 0 || sel.X != v.owner || sel.Selection != v.layout.array || sel.Type() != v.layout.array.Type {
		return false
	}
	fact := typecheck.Target.OwnershipSummaries[v.layout.factory]
	if fact.Result != fixedSliceResult || !validFixedSummary(v.layout.factory, fact) || v.owner.Type() != v.layout.ptr {
		return false
	}
	row := v.layout.ptr.Elem()
	return fact.SliceField > 0 && fact.SliceField <= uint64(row.NumFields()) && row.Field(int(fact.SliceField)-1) == sel.Selection &&
		fact.SliceLen == uint64(v.layout.length) && fact.SliceCap == uint64(sel.Type().NumElem()) &&
		types.Identical(s.Type(), v.layout.factory.Type().Result(0).Type) && types.Identical(s.Type().Elem(), sel.Type().Elem())
}

type packetPlan struct {
	inputs   map[*ir.Name]*packetInput
	receives map[*ir.UnaryExpr]bool
	channels map[*ir.Name]*packetLayout
	workers  map[*ir.Func]bool
	launches map[*ir.CallExpr]bool
	owners   map[*ir.Name]*packetLayout
	reads    map[*ir.SelectorExpr]bool
	headers  map[*ir.Name]*ir.Name
	bindings map[*ir.AssignStmt]packetView
}

func packetSource(x ir.Node) (*ir.Name, *ir.CallExpr) {
	p, ok := x.(*ir.Name)
	if !ok || p.Class != ir.PAUTO || p.IsClosureVar() || p.Addrtaken() {
		return nil, nil
	}
	as, ok := p.Defn.(*ir.AssignStmt)
	if !ok || !as.Def || as.X != p || !recordDecl(as, p) {
		return nil, nil
	}
	call, ok := as.Y.(*ir.CallExpr)
	if !ok || directTarget(call) == nil || len(call.Init()) != 0 || !recordArguments(p.Curfn, call) || call.GoDefer || !types.Identical(call.Type(), p.Type()) {
		return nil, nil
	}
	return p, call
}

func lowerPackets(pkg *ir.Package) map[*ir.AssignStmt]packetView {
	if base.Ctxt.Pkgpath != "main" {
		return nil
	}
	var main *ir.Func
	for _, fn := range pkg.Funcs {
		if fn.Sym().Name == "main" && concreteBody(fn) {
			main = fn
			break
		}
	}
	if main == nil {
		return nil
	}
	plan := packetPlan{channels: make(map[*ir.Name]*packetLayout)}
	ir.VisitList(main.Body, func(n ir.Node) {
		send, ok := n.(*ir.SendStmt)
		if !ok {
			return
		}
		ch, ok := send.Chan.(*ir.Name)
		if !ok || ch.Class != ir.PAUTO || ch.Type().Sym() != nil || ch.Curfn != main || plan.channels[ch] != nil {
			return
		}
		_, call := packetSource(send.Value)
		if call != nil {
			if layout := packetFactory(pkg, directTarget(call)); layout != nil && types.Identical(ch.Type().Elem(), call.Type()) {
				plan.channels[ch] = layout
			}
		}
	})
	if len(plan.channels) == 0 {
		return nil
	}
	plan.inputs = make(map[*ir.Name]*packetInput)
	plan.receives = make(map[*ir.UnaryExpr]bool)
	plan.workers = make(map[*ir.Func]bool)
	plan.launches = make(map[*ir.CallExpr]bool)
	plan.owners = make(map[*ir.Name]*packetLayout)
	plan.reads = make(map[*ir.SelectorExpr]bool)
	plan.headers = make(map[*ir.Name]*ir.Name)
	plan.bindings = make(map[*ir.AssignStmt]packetView)
	for ch := range plan.channels {
		as, ok := ch.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != ch || as.Y == nil || as.Y.Op() != ir.OMAKECHAN || ch.Addrtaken() || ch.IsClosureVar() {
			reject(ch, "record channel requires a fresh local channel")
			return nil
		}
	}
	// Bind the worker formal to the same allocation contract at every
	// launch, including launches sharing one entry function.
	for _, stmt := range main.Body {
		ir.Visit(stmt, func(n ir.Node) {
			switch x := n.(type) {
			case *ir.GoDeferStmt:
				if x.Op() == ir.OGO {
					plan.launch(x)
				}
			case *ir.SendStmt:
				ch, _ := x.Chan.(*ir.Name)
				if layout := plan.channels[ch]; layout != nil {
					p, call := packetSource(x.Value)
					if call == nil || p.Curfn != main || directTarget(call) != layout.factory {
						reject(x, "record channel requires one verified factory")
						return
					}
					plan.owners[p] = layout
				}
			}
		})
	}
	if base.Errors() != 0 {
		return nil
	}
	for call := range plan.launches {
		for i, arg := range call.Args {
			f := directTarget(call).Type().Param(i)
			param, _ := f.Nname.(*ir.Name)
			a, b := plan.channels[param], plan.channels[workerChannel(arg)]
			if a != b && (a == nil || b == nil || a.factory != b.factory) {
				reject(call, "inconsistent record channel at launch")
				return nil
			}
		}
	}
	// Collect every receiving binding before checking closure capture
	// lists. Package function order need not follow lexical nesting.
	for _, fn := range pkg.Funcs {
		plan.receivers(fn)
	}
	if base.Errors() != 0 {
		return nil
	}
	for _, fn := range pkg.Funcs {
		if !plan.check(fn) {
			return nil
		}
	}
	for _, fn := range pkg.Funcs {
		if fn == main || plan.workers[fn] {
			ir.WithFunc(fn, func() { plan.lower(fn) })
		}
	}
	return plan.bindings
}

func (p *packetPlan) launch(g *ir.GoDeferStmt) {
	fn := directTarget(g.Call)
	if fn == nil {
		return
	}
	call := g.Call.(*ir.CallExpr)
	for i, arg := range call.Args {
		layout := p.channels[workerChannel(arg)]
		if layout == nil {
			continue
		}
		if !concreteBody(fn) || types.IsExported(fn.Sym().Name) || fn.Sym().Linkname != "" ||
			len(call.Args) != fn.Type().NumParams() || len(call.Init()) != 0 || call.IsDDD {
			reject(call, "record channel requires a direct private worker")
			return
		}
		f := fn.Type().Param(i)
		param, ok := f.Nname.(*ir.Name)
		if !ok || !f.Type.IsChan() || f.Type.Sym() != nil || !f.Type.ChanDir().CanRecv() || param.Addrtaken() || param.IsClosureVar() {
			reject(call, "record channel requires a named receiver")
			return
		}
		p.channels[param] = layout
		p.workers[fn] = true
		p.launches[call] = true
	}
}

// Check every use before changing any type. The new representation is
// private to direct launches. In particular it must not escape via a
// callback, another channel, a captured name, or an exported signature.
func (p *packetPlan) check(fn *ir.Func) bool {
	for _, x := range fn.ClosureVars {
		if p.channels[x.Canonical()] != nil || p.owners[x.Canonical()] != nil {
			reject(x, "record transfers cannot be captured")
			return false
		}
	}
	var visit func(ir.Node, ir.Node, ir.Node) bool
	visit = func(n, parent, outer ir.Node) bool {
		x, ok := n.(*ir.Name)
		if !ok {
			return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, n, parent) })
		}
		if x.Class == ir.PFUNC && p.workers[x.Func] {
			call, ok := parent.(*ir.CallExpr)
			if !ok || call.Fun != x || !p.launches[call] {
				reject(n, "record worker requires a direct checked launch")
				return true
			}
		}
		if p.channels[x] != nil {
			switch a := parent.(type) {
			case *ir.Decl:
				return false
			case *ir.AssignStmt:
				if a == x.Defn && a.X == x {
					return false
				}
			case *ir.RangeStmt:
				if a.X == x {
					return false
				}
			case *ir.SendStmt:
				if a.Chan == x && x.Class == ir.PAUTO {
					return false
				}
			case *ir.UnaryExpr:
				if p.receives[a] || a.Op() == ir.OCLOSE || a.Op() == ir.OLEN || a.Op() == ir.OCAP {
					return false
				}
			case *ir.CallExpr:
				if p.launches[a] {
					return false
				}
			case *ir.ConvExpr:
				if call, ok := outer.(*ir.CallExpr); ok && p.launches[call] && workerChannel(a) == x {
					return false
				}
			}
			reject(x, "unsupported use of record channel")
			return true
		}
		if layout := p.owners[x]; layout != nil {
			switch a := parent.(type) {
			case *ir.Decl:
				return false
			case *ir.AssignStmt:
				if a == x.Defn && a.X == x {
					return false
				}
			case *ir.AssignListStmt:
				if p.inputs[x] != nil && a == p.inputs[x].def && a.Lhs[0] == x {
					return false
				}
			case *ir.RangeStmt:
				if a == x.Defn && a.Key == x {
					return false
				}
			case *ir.SendStmt:
				ch, _ := a.Chan.(*ir.Name)
				if dst := p.channels[ch]; dst != nil && dst.factory == layout.factory && a.Value == x && ch.Class == ir.PAUTO {
					return false
				}
			case *ir.SelectorExpr:
				if a.X == x && a.Op() == ir.ODOTPTR && a.Selection != nil && len(a.Init()) == 0 && a.Prealloc == nil {
					if scalar(a.Type()) {
						return false
					}
					if p.inputs[x] != nil {
						return false
					}
					if packetBorrow(a, outer) {
						if as, ok := outer.(*ir.AssignStmt); ok {
							b := recordLocal(fn, as)
							if b == nil || b.Defn != as || !recordDecl(as, b) || !types.Identical(b.Type(), a.Type()) {
								reject(a, "record borrow requires a fresh local slice")
								return true
							}
							p.bindings[as] = packetView{owner: x, layout: layout}
						}
						p.reads[a] = true
						return false
					}
					if idx, ok := outer.(*ir.IndexExpr); ok && idx.X == a && idx.Op() == ir.OINDEX {
						i := bound(idx.Index, -1)
						if layout.length == layout.array.Type.NumElem() || i >= 0 && i < layout.length {
							return false
						}
					}
				}
			}
			reject(x, "record transfer requires a direct field or in-bounds element")
			return true
		}
		return false
	}
	for _, stmt := range fn.Body {
		if visit(stmt, nil, nil) {
			return false
		}
	}
	return true
}

func (p *packetPlan) lower(fn *ir.Func) {
	if p.workers[fn] {
		params := slices.Clone(fn.Type().Params())
		for i, f := range params {
			x, _ := f.Nname.(*ir.Name)
			if layout := p.channels[x]; layout != nil {
				param := f.Copy()
				param.Type = types.NewChan(layout.ptr, f.Type.ChanDir())
				x.SetType(param.Type)
				params[i] = param
			}
		}
		fn.Nname.SetType(types.NewSignature(nil, params, fn.Type().Results()))
		fn.Pragma |= ir.Noinline
	}
	ir.VisitList(fn.Body, func(n ir.Node) {
		switch v := n.(type) {
		case *ir.AssignStmt:
			x, _ := v.X.(*ir.Name)
			if layout := p.channels[x]; layout != nil && x.Defn == v {
				t := types.NewChan(layout.ptr, types.Cboth)
				x.SetType(t)
				v.Y.SetType(t)
			}
			if layout := p.owners[x]; layout != nil && x.Defn == v && p.inputs[x] == nil {
				x.SetType(layout.ptr)
				v.Y = typecheck.Expr(ir.NewUnaryExpr(v.Y.Pos(), ir.ONEW, ir.TypeNode(layout.ptr.Elem())))
			}
		case *ir.ConvExpr:
			if layout := p.channels[workerChannel(v)]; layout != nil {
				v.SetType(types.NewChan(layout.ptr, v.Type().ChanDir()))
			}
		}
	})
	for _, x := range fn.Dcl {
		if input := p.inputs[x]; input != nil {
			p.lowerInput(fn, x, input)
		}
	}
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if sel, ok := n.(*ir.SelectorExpr); ok {
			x, _ := sel.X.(*ir.Name)
			if layout := p.owners[x]; layout != nil {
				if p.reads[sel] {
					return layout.slice(sel.Pos(), x)
				}
				if sel.Type().IsSlice() && p.headers[x] != nil {
					return p.headers[x]
				}
				return typecheck.Expr(ir.NewSelectorExpr(sel.Pos(), ir.OXDOT, x, sel.Selection.Sym))
			}
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	ir.EditChildrenWithHidden(fn, edit)
}
