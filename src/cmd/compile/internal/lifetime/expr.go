// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A place is an evaluated operand of an assignment or address
// operation. Evaluating it has not yet accessed the storage it names,
// so a nil pointer or an index out of range fails only at the access.
type place struct {
	kind  placeKind
	frame Ref     // the words, for placeFrame
	ptr   Ref     // the address, for placeMemory and placeMap
	off   int32   // of the words from ptr
	key   Ref     // for placeMap
	elem  bool    // the words stand for others as well, such as those of other elements
	mixed bool    // for placeFrame: the only word stands for all of a larger value
	index ir.Node // what selects the element, if that is the reason
	pos   int32   // of the element in a literal
	fail  bool    // the access may panic
	found bool    // for placeMap: the element exists
	typ   *types.Type
}

type placeKind uint8

const (
	placeBlank placeKind = iota
	placeFrame
	placeMemory
	placeMap
)

func isBlankOrNil(n ir.Node) bool { return n == nil || ir.IsBlank(n) }

// place evaluates the operands of an assignable expression.
func (b *builder) place(n ir.Node) place {
	if isBlankOrNil(n) {
		return place{}
	}
	switch n.Op() {
	case ir.ONAME:
		return b.namePlace(n.(*ir.Name))

	case ir.OLINKSYMOFFSET:
		return b.globalPlace(n.Type())

	case ir.OPAREN:
		return b.place(n.(*ir.ParenExpr).X)

	case ir.ODOT:
		n := n.(*ir.SelectorExpr)
		p := b.place(n.X)
		b.selectField(&p, n.X.Type(), n.Selection)
		return p

	case ir.ODOTPTR:
		n := n.(*ir.SelectorExpr)
		p := place{kind: placeMemory, ptr: b.value(n.X), fail: true, typ: n.X.Type().Elem()}
		b.selectField(&p, n.X.Type().Elem(), n.Selection)
		return p

	case ir.ODEREF:
		n := n.(*ir.StarExpr)
		if x := throughPointer(n); x != nil {
			p := b.namePlace(x)
			p.typ = n.Type()
			return p
		}
		return place{kind: placeMemory, ptr: b.value(n.X), fail: true, typ: n.Type()}

	case ir.OINDEX:
		n := n.(*ir.IndexExpr)
		if n.X.Type().IsString() {
			break
		}
		if n.X.Type().IsArray() {
			p := b.place(n.X)
			b.value(n.Index)
			p.elem, p.index = true, n
			p.fail = p.fail || !inBounds(n)
			p.typ = n.Type()
			if p.kind == placeFrame && b.layouts.of(p.typ).len() == 0 {
				p.frame.N = 0
			}
			return p
		}
		p := place{kind: placeMemory, ptr: b.value(n.X), elem: true, index: n, fail: true, typ: n.Type()}
		b.value(n.Index)
		return p

	case ir.OINDEXMAP:
		n := n.(*ir.IndexExpr)
		p := place{kind: placeMap, ptr: b.value(n.X), elem: true, index: n, fail: true, typ: n.Type()}
		p.key = b.value(n.Index)
		t := n.X.Type()
		p.off = b.layouts.of(t.Key()).len()
		if b.layouts.mapEntry(t).mixed {
			p.off = unknownOffset
		}
		return p
	}

	// The value has no address, but its parts can be selected.
	return place{kind: placeFrame, frame: b.evaluate(n), typ: n.Type()}
}

func (b *builder) namePlace(n *ir.Name) place {
	if n.Class == ir.PEXTERN {
		return b.globalPlace(n.Type())
	}
	if id, ok := b.addresses[n]; ok {
		// What happens to the number from here on is not known.
		b.emit(&Event{Op: OpExpose, Node: n, Src: b.whole(id), Cause: causeAddress})
	}
	if id, ok := b.names[n]; ok {
		return place{kind: placeFrame, frame: b.whole(id), typ: n.Type()}
	}
	if off, ok := b.captures[n]; ok {
		ptr := b.pointerTemp()
		b.emit(&Event{Op: OpLoad, Node: n, Dst: ptr, Ptr: b.Inputs[0], Off: off})
		return place{kind: placeMemory, ptr: ptr, typ: n.Type()}
	}
	b.unsupported(n, "name %v of class %v", n, n.Class)
	panic("unreachable")
}

func (b *builder) globalPlace(t *types.Type) place {
	return place{kind: placeMemory, ptr: b.whole(b.Global), off: unknownOffset, typ: t}
}

// selectField narrows p, a place of struct type t, to a field.
func (b *builder) selectField(p *place, t *types.Type, f *types.Field) {
	off, n := b.layouts.field(t, f), b.layouts.of(f.Type).len()
	p.typ = f.Type
	switch {
	case p.kind == placeFrame:
		if n == 0 || p.frame.N == 0 {
			p.frame.N = 0
		} else if off != unknownOffset && !p.mixed {
			p.frame.Off += off
			p.frame.N = n
		} else {
			// The field shares the only word with the rest of the struct,
			// and so do the parts of the field.
			p.elem, p.mixed = true, true
		}
	case off == unknownOffset || p.off == unknownOffset:
		p.off = unknownOffset
	default:
		p.off += off
	}
}

func inBounds(n *ir.IndexExpr) bool {
	if n.Bounded() {
		return true
	}
	return ir.IsSmallIntConst(n.Index) && ir.Int64Val(n.Index) < n.X.Type().NumElem()
}

// load reads p.
func (b *builder) load(p place, n ir.Node) Ref {
	switch p.kind {
	case placeFrame:
		if p.fail {
			b.check(n)
		}
		if p.elem && p.frame.N != 0 {
			dst := b.temp(p.typ)
			if dst != none {
				b.emit(&Event{Op: OpCopy, Node: n, Dst: dst, Src: p.frame, Part: true, Index: p.index})
			}
			return dst
		}
		return p.frame
	case placeMemory:
		dst := b.temp(p.typ)
		b.emit(&Event{Op: OpLoad, Node: n, Dst: dst, Ptr: p.ptr, Off: p.off, Fail: p.fail, Index: p.index})
		return dst
	case placeMap:
		// Looking up an element of a nil map is allowed, but hashing or
		// comparing an interface key can fail.
		b.examine(p.key, n)
		dst := b.temp(p.typ)
		b.emit(&Event{Op: OpLoad, Node: n, Dst: dst, Ptr: p.ptr, Off: p.off, Fail: true, Index: p.index})
		return dst
	}
	b.unsupported(n, "read of a blank variable")
	panic("unreachable")
}

// store writes v to p.
func (b *builder) store(p place, v Ref, n ir.Node) {
	switch p.kind {
	case placeFrame:
		if p.fail {
			b.check(n)
		}
		if p.frame.N != 0 {
			b.emit(&Event{Op: OpCopy, Node: n, Dst: p.frame, Src: v, Weak: p.elem, Index: p.index, Elem: p.pos})
		}
	case placeMemory:
		b.emit(&Event{Op: OpStore, Node: n, Ptr: p.ptr, Off: p.off, Src: v, Weak: p.elem, Fail: p.fail, Type: p.typ, Index: p.index})
	case placeMap:
		b.insert(&p, n)
		b.emit(&Event{Op: OpStore, Node: n, Ptr: p.ptr, Off: p.off, Src: v, Weak: true, Type: p.typ, Index: p.index})
	}
}

// insert adds the map element that p stands for, unless it exists.
func (b *builder) insert(p *place, n ir.Node) {
	if p.kind == placeMap && !p.found {
		b.emit(&Event{Op: OpStore, Node: n, Ptr: p.ptr, Src: p.key, Weak: true, Fail: true, Index: p.index})
		p.found = true
	}
}

func (b *builder) copy(dst, src Ref, n ir.Node) {
	if dst.N != 0 {
		b.emit(&Event{Op: OpCopy, Node: n, Dst: dst, Src: src})
	}
}

// addr returns the address of p.
func (b *builder) addr(p place, n ir.Node) Ref {
	dst := b.pointerTemp()
	switch p.kind {
	case placeFrame:
		s := b.Slots[p.frame.Slot]
		if s.Name == nil {
			b.unsupported(n, "address of a temporary")
		}
		if p.fail {
			b.check(n)
		}
		b.emit(&Event{Op: OpAddr, Node: n, Dst: dst, Src: p.frame, Site: b.variable(p.frame.Slot), Index: p.index})
	case placeMemory:
		b.emit(&Event{Op: OpShift, Node: n, Dst: dst, Src: p.ptr, Off: p.off, Fail: p.fail, Index: p.index})
	default:
		b.unsupported(n, "address of a map element")
	}
	return dst
}

// variable returns the site for a variable whose address is taken.
func (b *builder) variable(id slotID) siteID {
	s := b.Slots[id]
	if s.variable == noSite {
		s.variable = b.addSite(&Site{Kind: siteVariable, Node: s.Name, Type: types.NewPtr(s.Name.Type()), words: s.words})
	}
	return s.variable
}

func (b *builder) addSite(s *Site) siteID {
	s.frame = s.Kind != siteCall && inFrame(s.Node)
	b.Sites = append(b.Sites, s)
	return siteID(len(b.Sites) - 1)
}

func (b *builder) alloc(s *Site) Ref {
	dst := b.pointerTemp()
	b.emit(&Event{Op: OpAlloc, Node: s.Node, Dst: dst, Site: b.addSite(s)})
	return dst
}

// value returns the words of the value of n.
func (b *builder) value(n ir.Node) Ref {
	if n == nil {
		return none
	}
	if len(n.Init()) != 0 {
		b.unsupported(n, "%v with statements attached", n.Op())
	}
	return b.evaluate(n)
}

func (b *builder) values(list ir.Nodes) []Ref {
	refs := make([]Ref, len(list))
	for i, n := range list {
		refs[i] = b.value(n)
	}
	return refs
}

// evaluate computes the value of n. A call or another operation that can see
// the order of evaluation is never part of a larger expression, so the order
// of the operands does not matter.
func (b *builder) evaluate(n ir.Node) Ref {
	if isStatic(n) {
		return none
	}
	switch n.Op() {
	default:
		b.unsupported(n, "expression %v", n.Op())

	case ir.OLITERAL, ir.ONIL, ir.OTYPE, ir.ODYNAMICTYPE, ir.OGETCALLERSP:
		return none

	case ir.OGETG:
		return b.whole(b.Global)

	case ir.OPAREN:
		return b.value(n.(*ir.ParenExpr).X)

	case ir.ONAME:
		n := n.(*ir.Name)
		if n.Class == ir.PFUNC {
			return b.function0(n.Func, n)
		}
		return b.load(b.namePlace(n), n)

	case ir.OMETHEXPR:
		return b.function0(methodFunc(n.(*ir.SelectorExpr)), n)

	case ir.OLINKSYMOFFSET:
		return b.load(b.globalPlace(n.Type()), n)

	case ir.ODOT, ir.ODOTPTR, ir.ODEREF, ir.OINDEXMAP:
		return b.load(b.place(n), n)

	case ir.OINDEX:
		x := n.(*ir.IndexExpr)
		if !x.X.Type().IsString() {
			return b.load(b.place(n), n)
		}
		s := b.value(x.X)
		b.value(x.Index)
		b.emit(&Event{Op: OpUse, Node: n, Ptr: s, Fail: true})
		return none

	case ir.OADDR:
		return b.addr(b.place(n.(*ir.AddrExpr).X), n)

	case ir.OPTRLIT:
		n := n.(*ir.AddrExpr)
		v := b.value(n.X)
		p := b.alloc(&Site{Kind: siteLiteral, Node: n, Type: n.Type(), words: b.layouts.of(n.X.Type())})
		if v.N != 0 {
			b.emit(&Event{Op: OpStore, Node: n, Ptr: p, Src: v})
		}
		return p

	case ir.OSTRUCTLIT, ir.OARRAYLIT:
		return b.valueLit(n.(*ir.CompLitExpr))

	case ir.OSLICELIT:
		n := n.(*ir.CompLitExpr)
		l, _ := b.layouts.pointee(n.Type())
		p := b.alloc(&Site{Kind: siteLiteral, Node: n, Type: n.Type(), words: l, many: true})
		for i, elem := range n.List {
			x := elem
			if x.Op() == ir.OKEY {
				x = x.(*ir.KeyExpr).Value
			}
			mark := len(b.temps)
			if v := b.value(x); v.N != 0 {
				b.emit(&Event{Op: OpStore, Node: elem, Ptr: p, Src: v, Weak: true, Index: n, Elem: int32(i)})
			}
			b.endTemps(mark)
		}
		return p

	case ir.OMAPLIT:
		// The entries that are left are read-only data. For the others,
		// assignments follow.
		return b.alloc(&Site{Kind: siteLiteral, Node: n, Type: n.Type(), words: b.layouts.mapEntry(n.Type()), many: true})

	case ir.ONEW:
		return b.alloc(&Site{Kind: siteNew, Node: n, Type: n.Type(), words: b.layouts.of(n.Type().Elem())})

	case ir.OMAKESLICE, ir.OMAKEMAP, ir.OMAKECHAN:
		n := n.(*ir.MakeExpr)
		b.value(n.Len)
		b.value(n.Cap)
		if !inFrame(n) || n.Len.Op() != ir.OLITERAL {
			b.check(n) // even a constant size may be too large
		}
		l, _ := b.layouts.pointee(n.Type())
		return b.alloc(&Site{Kind: siteMake, Node: n, Type: n.Type(), words: l, many: true})

	case ir.OMAKESLICECOPY:
		// A make and the copy statement that followed it, from the slice Cap.
		n := n.(*ir.MakeExpr)
		b.value(n.Len)
		src := b.value(n.Cap)
		b.check(n)
		l, _ := b.layouts.pointee(n.Type())
		p := b.alloc(&Site{Kind: siteMake, Node: n, Type: n.Type(), words: l, many: true})
		elem := n.Type().Elem()
		v := b.temp(elem)
		b.emit(&Event{Op: OpLoad, Node: n, Dst: v, Ptr: src})
		b.emit(&Event{Op: OpStore, Node: n, Ptr: p, Src: v, Weak: true, Type: elem})
		return p

	case ir.OCLOSURE:
		return b.closure(n.(*ir.ClosureExpr))

	case ir.OMETHVALUE:
		n := n.(*ir.SelectorExpr)
		v := b.value(n.X)
		if n.X.Type().IsInterface() {
			b.check(n)
		}
		l := b.layouts.of(n.X.Type())
		p := b.alloc(&Site{Kind: siteMethodValue, Node: n, Type: n.Type(), words: l, fn: methodFunc(n)})
		if v.N != 0 {
			b.emit(&Event{Op: OpStore, Node: n, Ptr: p, Src: v, Lend: true})
		}
		return p

	case ir.ONOT, ir.OPLUS, ir.ONEG, ir.OBITNOT, ir.OREAL, ir.OIMAG:
		b.value(n.(*ir.UnaryExpr).X)
		return none

	case ir.OITAB:
		// The word that describes the type refers to static storage.
		b.value(n.(*ir.UnaryExpr).X)
		return none

	case ir.OCHECKNIL:
		b.value(n.(*ir.UnaryExpr).X)
		b.check(n)
		return none

	case ir.OIDATA, ir.OSPTR, ir.OUNSAFESTRINGDATA, ir.OUNSAFESLICEDATA:
		return b.value(n.(*ir.UnaryExpr).X)

	case ir.OUNSAFEADD:
		n := n.(*ir.BinaryExpr)
		x := b.value(n.X)
		b.value(n.Y)
		return b.shift(x, unknownOffset, n)

	case ir.OUNSAFESLICE, ir.OUNSAFESTRING:
		n := n.(*ir.BinaryExpr)
		x := b.value(n.X)
		b.value(n.Y)
		b.check(n)
		// The elements may be neighboring fields, of any type.
		b.Untyped = true
		return b.shift(x, unknownOffset, n)

	case ir.OCOMPLEX, ir.OSUB, ir.OOR, ir.OXOR, ir.OMUL, ir.OAND, ir.OANDNOT, ir.OADD:
		n := n.(*ir.BinaryExpr)
		b.value(n.X)
		b.value(n.Y)
		return none

	case ir.ODIV, ir.OMOD, ir.OLSH, ir.ORSH:
		n := n.(*ir.BinaryExpr)
		b.value(n.X)
		b.value(n.Y)
		if arithmeticFails(n.Op(), n.Y) {
			b.check(n)
		}
		return none

	case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
		n := n.(*ir.BinaryExpr)
		if n.X.Type().IsUintptr() {
			for _, x := range append(b.address(n.X), b.address(n.Y)...) {
				b.examine(x, n)
			}
			return none
		}
		x := b.value(n.X)
		y := b.value(n.Y)
		if !ir.IsNil(n.X) && !ir.IsNil(n.Y) {
			b.compare(n, x, y, n.X.Type(), n.Y.Type())
		}
		return none

	case ir.OADDSTR:
		n := n.(*ir.AddStringExpr)
		return b.concat(n, n.Type(), n.List, b.values(n.List))

	case ir.OBYTES2STR, ir.ORUNES2STR, ir.OSTR2BYTES, ir.OSTR2RUNES, ir.ORUNESTR:
		if sum := notMade(n); sum != nil {
			// The runtime does both in one step.
			for _, v := range b.values(sum.(*ir.AddStringExpr).List) {
				b.examine(v, n)
			}
		} else {
			b.examine(b.value(n.(*ir.ConvExpr).X), n)
		}
		return b.alloc(&Site{Kind: siteString, Node: n, Type: n.Type(), words: new(layout), many: true})

	case ir.OBYTES2STRTMP, ir.OSTR2BYTESTMP:
		return b.value(n.(*ir.ConvExpr).X)

	case ir.OCONV, ir.OCONVNOP:
		return b.convert(n.(*ir.ConvExpr))

	case ir.OCONVIFACE:
		n := n.(*ir.ConvExpr)
		v := b.value(n.X)
		if n.X.Type().IsInterface() {
			return v
		}
		if isStatic(n.X) {
			return none
		}
		return b.box(v, n.X.Type(), n)

	case ir.OSLICE2ARRPTR:
		v := b.value(n.(*ir.ConvExpr).X)
		b.check(n)
		return v

	case ir.OSLICE2ARR:
		x := b.value(n.(*ir.ConvExpr).X)
		return b.load(place{kind: placeMemory, ptr: x, elem: true, fail: true, typ: n.Type()}, n)

	case ir.OSLICE, ir.OSLICEARR, ir.OSLICESTR, ir.OSLICE3, ir.OSLICE3ARR:
		n := n.(*ir.SliceExpr)
		x := b.value(n.X)
		b.value(n.Low)
		b.value(n.High)
		b.value(n.Max)
		b.check(n)
		if x.N == 0 {
			return x
		}
		dst := b.temp(n.Type())
		b.emit(&Event{Op: OpShift, Node: n, Dst: dst, Src: x, Index: n})
		return dst

	case ir.ODOTTYPE, ir.ODOTTYPE2:
		return b.assert(b.value(n.(*ir.TypeAssertExpr).X), n, n.Op() == ir.ODOTTYPE)

	case ir.ODYNAMICDOTTYPE, ir.ODYNAMICDOTTYPE2:
		return b.assert(b.value(n.(*ir.DynamicTypeAssertExpr).X), n, n.Op() == ir.ODYNAMICDOTTYPE)

	case ir.ORECV:
		n := n.(*ir.UnaryExpr)
		return b.receive(b.value(n.X), n.X.Type(), n)

	case ir.OCALLFUNC, ir.OCALLINTER:
		results := b.call(n.(*ir.CallExpr))
		if len(results) > 1 {
			b.unsupported(n, "call with %d results used as a value", len(results))
		}
		if len(results) == 0 {
			return none
		}
		return results[0]

	case ir.OLEN, ir.OCAP:
		if conv := notMade(n); conv != nil {
			x := b.value(conv.(*ir.ConvExpr).X)
			if conv.Op() == ir.OSTR2RUNES {
				b.examine(x, n) // to count them
			}
			return none
		}
		n := n.(*ir.UnaryExpr)
		x := b.value(n.X)
		if t := n.X.Type(); t.IsMap() || t.IsChan() {
			b.emit(&Event{Op: OpLoad, Node: n, Ptr: x})
		}
		return none

	case ir.OMIN, ir.OMAX:
		n := n.(*ir.CallExpr)
		vals := b.values(n.Args)
		dst := b.temp(n.Type())
		if dst == none {
			return none
		}
		for i, v := range vals {
			b.examine(v, n)
			b.emit(&Event{Op: OpCopy, Node: n, Dst: dst, Src: v, Maybe: i != 0})
		}
		return dst

	case ir.OAPPEND:
		return b.append(n.(*ir.CallExpr))

	case ir.OCOPY:
		n := n.(*ir.BinaryExpr)
		dst, src := b.value(n.X), b.value(n.Y)
		t := n.X.Type().Elem()
		v := b.temp(t)
		b.emit(&Event{Op: OpLoad, Node: n, Dst: v, Ptr: src})
		b.emit(&Event{Op: OpStore, Node: n, Ptr: dst, Src: v, Weak: true, Type: t})
		return none

	case ir.ODELETE:
		n := n.(*ir.CallExpr)
		m, key := b.value(n.Args[0]), b.value(n.Args[1])
		b.examine(key, n)
		b.emit(&Event{Op: OpStore, Node: n, Ptr: m, Weak: true, Fail: true})
		return none

	case ir.OCLEAR:
		x := n.(*ir.UnaryExpr).X
		e := &Event{Op: OpStore, Node: n, Ptr: b.value(x), Weak: true}
		if x.Type().IsSlice() {
			e.Type = x.Type().Elem() // the elements become zero
		}
		b.emit(e)
		return none

	case ir.OCLOSE:
		x := b.value(n.(*ir.UnaryExpr).X)
		b.emit(&Event{Op: OpUse, Node: n, Ptr: x, Fail: true})
		return none

	case ir.OPANIC:
		x := b.value(n.(*ir.UnaryExpr).X)
		// The deferred calls that run next can get the value.
		b.emit(&Event{Op: OpExpose, Node: n, Src: x, Cause: causePanic})
		b.check(n)
		if b.cur != nil {
			b.cur.Succs = nil
			b.cur = nil
		}
		return none

	case ir.OPRINT, ir.OPRINTLN:
		for _, x := range b.values(n.(*ir.CallExpr).Args) {
			b.examine(x, n)
		}
		return none

	case ir.ORECOVER:
		b.Recovers = true
		// The value was given to panic, by a function that no longer runs.
		dst := b.temp(n.Type())
		b.copy(dst, b.whole(b.Global), n)
		return dst
	}
	panic("unreachable")
}

// function0 returns the value of a function that captures nothing. If it is
// not known which one n stands for, fn is nil.
func (b *builder) function0(fn *ir.Func, n ir.Node) Ref {
	dst := b.pointerTemp()
	b.emit(&Event{Op: OpFunc, Node: n, Dst: dst, Fn: fn})
	return dst
}

// methodFunc returns the function that the method expression or method
// value n runs, or nil if it is not known. A method of an interface has no
// name. If the operand is not the receiver, as in (*T).M for a method of T
// or of a field embedded in T, the function is a wrapper that the compiler
// adds later. It passes something else to the method that n names.
func methodFunc(n *ir.SelectorExpr) *ir.Func {
	name := ir.MethodExprName(n)
	if name == nil || !types.Identical(n.X.Type(), n.Selection.Type.Recv().Type) {
		return nil
	}
	return name.Func
}

// staticCallee returns the function that a call of n runs, or nil if that
// depends on a value.
func staticCallee(n ir.Node) *ir.Func {
	switch n := n.(type) {
	case *ir.SelectorExpr:
		if n.Op() == ir.OMETHEXPR {
			return methodFunc(n)
		}
	case *ir.Name:
		if n.Class == ir.PFUNC {
			return n.Func
		}
	case *ir.ClosureExpr:
		if len(n.Func.ClosureVars) == 0 {
			return n.Func
		}
	}
	return nil
}

func (b *builder) shift(x Ref, off int32, n ir.Node) Ref {
	if x.N == 0 {
		return x
	}
	dst := b.pointerTemp()
	b.emit(&Event{Op: OpShift, Node: n, Dst: dst, Src: x, Off: off})
	return dst
}

// examine records that the storage x refers to is read, such as the
// bytes of a string.
func (b *builder) examine(x Ref, n ir.Node) {
	for i := range x.N {
		b.emit(&Event{Op: OpUse, Node: n, Ptr: Ref{x.Slot, x.Off + i, 1}})
	}
}

// compare records a comparison of x and y. Comparing addresses needs
// both objects to exist, because storage can be used again. Comparing
// interfaces fails if their dynamic type is not comparable.
func (b *builder) compare(n ir.Node, x, y Ref, xt, yt *types.Type) {
	b.examine(x, n)
	b.examine(y, n)
	if hasInterface(xt) || hasInterface(yt) {
		b.check(n)
	}
}

func hasInterface(t *types.Type) bool {
	switch {
	case t == nil:
		return false
	case t.IsInterface():
		return true
	case t.IsArray():
		return hasInterface(t.Elem())
	case t.IsStruct():
		for _, f := range t.Fields() {
			if hasInterface(f.Type) {
				return true
			}
		}
	}
	return false
}

func arithmeticFails(op ir.Op, y ir.Node) bool {
	if y.Op() == ir.OLITERAL {
		return false
	}
	switch op {
	case ir.ODIV, ir.OMOD:
		return y.Type().IsInteger()
	case ir.OLSH, ir.ORSH:
		return y.Type().IsSigned()
	}
	return false
}

// cond evaluates a condition for its effect on control flow.
func (b *builder) cond(n ir.Node, yes, no *Block) {
	if n.Op() == ir.OLITERAL {
		if ir.BoolVal(n) {
			b.jump(yes)
		} else {
			b.jump(no)
		}
		return
	}
	b.init(n)
	b.evaluate(n)
	b.branch(n, yes, no)
}

// valueLit builds a struct or array in a temporary.
func (b *builder) valueLit(n *ir.CompLitExpr) Ref {
	t := n.Type()
	dst := b.temp(t)
	if dst != none {
		b.copy(dst, none, n)
	}
	for i, elem := range n.List {
		x := elem
		p := place{kind: placeFrame, frame: dst, typ: t}
		if y, ok := x.(*ir.StructKeyExpr); ok {
			b.selectField(&p, t, y.Field)
			x = y.Value
		} else {
			p.elem, p.index, p.pos = true, n, int32(i)
			if y, ok := x.(*ir.KeyExpr); ok {
				x = y.Value
			}
		}
		mark := len(b.temps)
		v := b.value(x)
		if v.N != 0 {
			b.store(p, v, elem)
		}
		b.endTemps(mark)
	}
	return dst
}

func (b *builder) closure(n *ir.ClosureExpr) Ref {
	fn := n.Func
	if len(fn.ClosureVars) == 0 {
		return b.function0(fn, n)
	}
	p := b.alloc(&Site{Kind: siteClosure, Node: n, Type: n.Type(), words: b.closureLayout(fn), fn: fn})
	off := int32(0)
	for _, cv := range fn.ClosureVars {
		if cv.Outer == nil {
			b.unsupported(n, "closure with a hidden parameter")
		}
		var v Ref
		if cv.Byval() {
			if v = b.load(b.namePlace(cv.Outer), n); v.N == 0 {
				continue
			}
		} else {
			v = b.addr(b.namePlace(cv.Outer), n)
		}
		b.emit(&Event{Op: OpStore, Node: n, Ptr: p, Off: off, Src: v, Lend: true})
		off += v.N
	}
	return p
}

func (b *builder) convert(n *ir.ConvExpr) Ref {
	from, to := n.X.Type(), n.Type()
	if from.IsUintptr() && to.IsUnsafePtr() {
		list := b.address(n.X)
		if len(list) == 0 {
			// The number may be the address of anything that was converted
			// to one, all of which is out of the analysis's control.
			return b.whole(b.Global)
		}
		return b.shift(b.anyOf(list, n), unknownOffset, n)
	}
	v := b.value(n.X)
	if from.IsUnsafePtr() != to.IsUnsafePtr() {
		b.Recasts = b.Recasts || from.IsPtr() && leadsToMap(from) || to.IsPtr() && leadsToMap(to)
	}
	switch {
	case from.Kind() == types.TNIL || to.Kind() == types.TNIL:
		return v
	case from.IsUnsafePtr() && !to.IsUnsafePtr() && b.layouts.of(to).len() != 0:
		b.Untyped = true
		if to.IsPtr() && hasUintptr(to.Elem()) {
			// An address may be read as a number, or the other way around.
			// The headers in package reflect are made for that.
			b.emit(&Event{Op: OpExpose, Node: n, Src: v, Cause: causeAddress})
		}
		return b.shift(v, unknownOffset, n)
	case v.N != 0 && b.layouts.of(to).len() == 0:
		if x, ok := n.X.(*ir.Name); ok && b.lent[x] {
			return none // Call.Lent has it
		}
		b.emit(&Event{Op: OpExpose, Node: n, Src: v, Cause: causeAddress})
		return none
	}
	return v
}

// address evaluates n, a uintptr, and returns the pointers that it is
// calculated from. They are not exposed. The caller has to see to it that the
// number has no use that the analysis does not follow.
//
// The rules of package unsafe allow a program to add an offset to an address,
// to subtract one, and to round with &^, if the result stays in the same
// storage. So an operand that is only a number does not matter there. With
// another operator it could be an address that the result reveals.
func (b *builder) address(n ir.Node) []Ref {
	if len(n.Init()) != 0 {
		b.unsupported(n, "%v with statements attached", n.Op())
	}
	switch n.Op() {
	case ir.OPAREN:
		return b.address(n.(*ir.ParenExpr).X)

	case ir.ONAME:
		if id, ok := b.addresses[n.(*ir.Name)]; ok {
			return []Ref{b.whole(id)}
		}

	case ir.OCONV, ir.OCONVNOP:
		n := n.(*ir.ConvExpr)
		if n.X.Type().IsUintptr() {
			return b.address(n.X)
		}
		if n.X.Type().IsUnsafePtr() {
			if v := b.value(n.X); v.N != 0 {
				return []Ref{v}
			}
			return nil
		}

	case ir.OPLUS, ir.ONEG, ir.OBITNOT:
		return b.address(n.(*ir.UnaryExpr).X)

	case ir.OADD, ir.OSUB, ir.OANDNOT, ir.OOR, ir.OXOR, ir.OAND, ir.OMUL, ir.ODIV, ir.OMOD:
		n := n.(*ir.BinaryExpr)
		list := append(b.address(n.X), b.address(n.Y)...)
		if arithmeticFails(n.Op(), n.Y) {
			b.check(n)
		}
		offset := n.Op() == ir.OADD || n.Op() == ir.OSUB || n.Op() == ir.OANDNOT
		if len(list) != 0 && !offset && n.X.Op() != ir.OLITERAL && n.Y.Op() != ir.OLITERAL {
			list = append(list, b.whole(b.Global))
		}
		return list

	case ir.OLSH, ir.ORSH:
		n := n.(*ir.BinaryExpr)
		list := b.address(n.X)
		b.value(n.Y)
		if arithmeticFails(n.Op(), n.Y) {
			b.check(n)
		}
		return list
	}
	b.value(n)
	return nil
}

// anyOf returns a pointer that is one of list, which is not empty.
func (b *builder) anyOf(list []Ref, n ir.Node) Ref {
	if len(list) == 1 {
		return list[0]
	}
	dst := b.pointerTemp()
	for i, x := range list {
		b.emit(&Event{Op: OpCopy, Node: n, Dst: dst, Src: x, Maybe: i != 0, Lend: true})
	}
	return dst
}

// assignAddress translates n if it assigns a number to a variable. If the
// number is calculated from pointers and the variable never gets another one, a
// slot takes the pointers. The slot is not responsible for what they refer to.
// Using the variable in a calculation that address follows reads the slot, and
// any other use exposes the pointers, see namePlace.
func (b *builder) assignAddress(n *ir.AssignStmt) bool {
	x, ok := n.X.(*ir.Name)
	if !ok || n.Y == nil || !x.Type().IsUintptr() || x.Class != ir.PAUTO || x.Defn != ir.Node(n) {
		return false
	}
	list := b.address(n.Y)
	if len(list) == 0 {
		return true
	}
	if ir.Reassigned(x) {
		for _, v := range list {
			b.emit(&Event{Op: OpExpose, Node: n, Src: v, Cause: causeAddress})
		}
		return true
	}
	t := types.Types[types.TUNSAFEPTR]
	id := b.addSlot(&Slot{Kind: slotTemp, typ: t, words: b.layouts.of(t)})
	b.addresses[x] = id
	b.emit(&Event{Op: OpCopy, Node: n, Dst: b.whole(id), Src: b.anyOf(list, n), Lend: true})
	return true
}

// hasUintptr reports whether a value of type t contains a uintptr.
func hasUintptr(t *types.Type) bool {
	switch {
	case t.IsStruct():
		return slices.ContainsFunc(t.Fields(), func(f *types.Field) bool { return hasUintptr(f.Type) })
	case t.IsArray():
		return hasUintptr(t.Elem())
	}
	return t.IsUintptr()
}

// box converts v, a value of the concrete type t, to an interface.
func (b *builder) box(v Ref, t *types.Type, n ir.Node) Ref {
	if types.IsDirectIface(t) {
		return v
	}
	if t.Size() == 0 || isByte(t) {
		return none // static data
	}
	p := b.alloc(&Site{Kind: siteBox, Node: n, Type: types.NewPtr(t), words: b.layouts.of(t)})
	if hasPointers(t) {
		b.emit(&Event{Op: OpStore, Node: n, Ptr: p, Src: v, Lend: true, Type: t})
	}
	return p
}

func (b *builder) assert(x Ref, n ir.Node, fail bool) Ref {
	t := n.Type()
	if fail {
		b.check(n)
	}
	if fail && t.IsInterface() {
		return x
	}
	dst := b.temp(t)
	b.emit(&Event{Op: OpUnbox, Node: n, Dst: dst, Src: x, Type: t})
	return dst
}

func (b *builder) receive(ch Ref, t *types.Type, n ir.Node) Ref {
	dst := b.temp(t.Elem())
	b.emit(&Event{Op: OpLoad, Node: n, Dst: dst, Ptr: ch})
	return dst
}

func (b *builder) send(ch, v Ref, n ir.Node) {
	b.emit(&Event{Op: OpStore, Node: n, Ptr: ch, Src: v, Weak: true, Fail: true})
}

func (b *builder) append(n *ir.CallExpr) Ref {
	s := b.value(n.Args[0])
	elem := n.Args[0].Type().Elem()
	var vals []Ref
	made := notMade(n)
	extend := made != nil
	if extend {
		// Package walk only makes room for more elements, which are zero.
		b.value(made.(*ir.MakeExpr).Len)
	} else {
		vals = b.values(n.Args[1:])
	}

	// The result is the old array or a new one with the same elements.
	// Growing fails if the length overflows.
	b.check(n)
	l, _ := b.layouts.pointee(n.Type())
	grown := b.alloc(&Site{Kind: siteAppend, Node: n, Type: n.Type(), words: l, many: true, maybe: true})
	if s.N != 0 {
		old := b.temp(elem)
		b.emit(&Event{Op: OpLoad, Node: n, Dst: old, Ptr: s})
		if old.N != 0 {
			b.emit(&Event{Op: OpStore, Node: n, Ptr: grown, Src: old, Weak: true})
		}
	}
	dst := b.temp(n.Type())
	b.copy(dst, s, n)
	b.emit(&Event{Op: OpCopy, Node: n, Dst: dst, Src: grown, Maybe: true, Move: true})
	if n.IsDDD && !extend {
		// The elements may be in the old array, which has to exist until
		// they are copied.
		v := b.temp(elem)
		b.emit(&Event{Op: OpLoad, Node: n, Dst: v, Ptr: vals[0]})
		vals[0] = v
	}
	if extend {
		vals = []Ref{none} // the new elements may be in the old array
	}
	for _, v := range vals {
		b.emit(&Event{Op: OpStore, Node: n, Ptr: dst, Src: v, Weak: true, Type: elem})
	}
	return dst
}

// concat returns the concatenation of the strings vals, the values of list.
// If all but one are empty, runtime.concatstrings returns that one.
func (b *builder) concat(n ir.Node, t *types.Type, list []ir.Node, vals []Ref) Ref {
	for _, v := range vals {
		b.examine(v, n)
	}
	site := &Site{Kind: siteString, Node: n, Type: t, words: new(layout)}
	made := b.alloc(site)
	dst := b.temp(t)
	b.copy(dst, none, n)
	for i, v := range vals {
		others := slices.ContainsFunc(list, func(x ir.Node) bool { return x != list[i] && isText(x) })
		if !others && v.N != 0 {
			site.maybe = true
			b.emit(&Event{Op: OpCopy, Node: n, Dst: dst, Src: v, Maybe: true})
		}
	}
	b.emit(&Event{Op: OpCopy, Node: n, Dst: dst, Src: made, Maybe: true, Move: true})
	return dst
}

func (b *builder) assignOp(n *ir.AssignOpStmt) {
	p := b.place(n.X)
	old := b.load(p, n)
	v := b.value(n.Y)
	if p.kind == placeMemory && p.ptr.N != 0 {
		p.fail = false // the read would have failed
	}
	if n.AsOp == ir.OADD && n.X.Type().IsString() {
		b.store(p, b.concat(n, n.X.Type(), []ir.Node{n.X, n.Y}, []Ref{old, v}), n)
		return
	}
	if arithmeticFails(n.AsOp, n.Y) {
		b.check(n)
	}
	b.store(p, none, n)
}

// operands evaluates the callee and arguments of a call.
func (b *builder) operands(n *ir.CallExpr) *Call {
	if x, ok := n.Fun.(*ir.Name); ok && x.Sym().Pkg == ir.Pkgs.Runtime && x.Sym().Name == "deferrangefunc" {
		// The body defers calls that run when this function returns, and
		// that may stop its panic.
		b.unsupported(n, "range over a function whose body has a defer statement")
	}
	call := &Call{Fun: none}
	if n.Op() == ir.OCALLINTER {
		call.Iface = true
		call.Args = append(call.Args, b.value(n.Fun.(*ir.SelectorExpr).X))
	} else if fn := staticCallee(n.Fun); fn != nil {
		call.Static = fn
		if lends(fn) {
			for _, x := range n.KeepAlive {
				b.lent[x] = true
				call.Lent = append(call.Lent, b.load(b.namePlace(x), n))
			}
		}
	} else {
		call.Fun = b.value(n.Fun)
	}
	call.Args = append(call.Args, b.values(n.Args)...)
	return call
}

// lends reports whether fn has the storage whose address it gets as a uintptr only
// until it returns, if escape analysis has found that the caller must keep it alive.
// The rules of package unsafe say so for a system call, and for functions implemented
// in assembly.
//
// The function must not have a way to give the address back as a pointer. One that
// another package provides may be written in Go, and so may one with
// go:uintptrescapes, which all packages can use. They could make a pointer from the
// number and keep it. If there is no go:linkname here, package gc finds out that this
// package has no body for the function, and adds go:uintptrescapes.
//
// A program that makes a pointer from a number that the function returns is wrong if
// that is one of the addresses. With a collector, too, the storage may be gone when
// the call is over.
func lends(fn *ir.Func) bool {
	sym := fn.Sym()
	if fn.Pragma&ir.UintptrEscapes != 0 || sym.Linkname != "" && sym.Linkname != sym.Pkg.Path+"."+sym.Name {
		return false
	}
	return !slices.ContainsFunc(slices.Concat(fn.Type().RecvParams(), fn.Type().Results()), func(f *types.Field) bool {
		return hasPointers(f.Type)
	})
}

func (b *builder) call(n *ir.CallExpr) []Ref {
	return b.emitCall(n, b.operands(n), n.Fun.Type().Results())
}

func (b *builder) emitCall(n ir.Node, call *Call, results []*types.Field) []Ref {
	for _, f := range results {
		r := b.temp(f.Type)
		var sites []siteID
		for _, t := range b.types(r) {
			l, many := b.layouts.pointee(t)
			mixed := b.layouts.of(f.Type).mixed
			sites = append(sites, b.addSite(&Site{Kind: siteCall, Node: n, Type: t, mixed: mixed, words: l, many: many}))
		}
		call.Results = append(call.Results, r)
		call.Sites = append(call.Sites, sites)
	}
	b.emit(&Event{Op: OpCall, Node: n, Call: call, Fail: true})
	return call.Results
}
