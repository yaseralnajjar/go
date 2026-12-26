// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"fmt"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A builder translates the body of one function into a Graph.
//
// The translation never guesses. An IR form it does not know stops it,
// and the function is reported as not analyzed.
type builder struct {
	*Graph
	names    map[*ir.Name]slotID // variables of this function, including captures by value
	captures map[*ir.Name]int32  // captures by reference, as offsets into the closure
	uses     map[*ir.Name]varUse // for the package
	ready    map[ir.Node]Ref     // operands evaluated ahead of the rest of their statement
	keys     map[ir.Node]Ref     // copies of map keys, by the operation that uses the key
	inPlace  map[ir.Node]bool    // conversions that may not make a copy

	cur     *Block // nil after a statement that does not complete
	scopes  [][]slotID
	temps   []slotID // in use by the statements being translated
	free    map[*types.Type][]slotID
	targets []target
	labels  map[*types.Sym]*Block
	next    *Block // body of the following switch case, for fallthrough
	ret     *Block
	defers  []*deferred
}

// A target is an enclosing statement that break or continue can name.
type target struct {
	label     *types.Sym
	brk, cont *Block // cont is nil for switch and select
	depth     int    // number of scopes that stay open
}

// A deferred is one defer statement. Its operands have slots that last
// until the function exits.
type deferred struct {
	node ir.Node
	slot slotID // marks the registration, and holds the function value if there is one
	call *Call
}

// An unsupported error says why a function cannot be analyzed.
type unsupported struct {
	node ir.Node
	why  string
}

func (b *builder) unsupported(n ir.Node, format string, args ...any) {
	panic(&unsupported{n, fmt.Sprintf(format, args...)})
}

// build translates fn. If fn has a form that is not modeled it returns
// the reason instead of a graph.
func build(fn *ir.Func, l *layouts, uses map[*ir.Name]varUse) (g *Graph, fail *unsupported) {
	b := &builder{
		Graph:    &Graph{Fn: fn, layouts: l},
		names:    make(map[*ir.Name]slotID),
		captures: make(map[*ir.Name]int32),
		uses:     uses,
		ready:    make(map[ir.Node]Ref),
		keys:     make(map[ir.Node]Ref),
		inPlace:  inPlace(fn),
		free:     make(map[*types.Type][]slotID),
		labels:   make(map[*types.Sym]*Block),
	}
	defer func() {
		if e := recover(); e != nil {
			var ok bool
			if fail, ok = e.(*unsupported); !ok {
				panic(e)
			}
			g = nil
		}
	}()
	b.function()
	return b.Graph, nil
}

func (b *builder) function() {
	b.Global = b.addSlot(&Slot{Kind: slotGlobal, words: b.layouts.of(types.Types[types.TUNSAFEPTR])})
	b.Entry = b.newBlock()
	b.Fail = b.newBlock()
	b.ret = b.newBlock()
	b.cur = b.Entry

	if len(b.Fn.ClosureVars) != 0 {
		ctx := b.addSlot(&Slot{Kind: slotInput, words: b.layouts.of(types.Types[types.TUNSAFEPTR])})
		b.Inputs = append(b.Inputs, b.whole(ctx))
		b.captured(b.whole(ctx))
	}
	for _, n := range b.Fn.Dcl {
		s := &Slot{Name: n, words: b.layouts.of(n.Type())}
		switch n.Class {
		case ir.PPARAM:
			s.Kind = slotInput
		case ir.PPARAMOUT:
			s.Kind = slotResult
		case ir.PAUTO:
			s.Kind = slotLocal
		default:
			b.unsupported(n, "variable of class %v", n.Class)
		}
		b.names[n] = b.addSlot(s)
	}
	// Callers rely on the order of the signature. A parameter that the
	// body cannot name still has a place in it.
	operands := func(fields []*types.Field, kind slotKind) (list []Ref) {
		for _, f := range fields {
			n, _ := f.Nname.(*ir.Name)
			id, ok := b.names[n]
			if !ok {
				id = b.addSlot(&Slot{Kind: kind, words: b.layouts.of(f.Type)})
			}
			list = append(list, b.whole(id))
		}
		return list
	}
	b.Inputs = append(b.Inputs, operands(b.Fn.Type().RecvParams(), slotInput)...)
	b.Results = operands(b.Fn.Type().Results(), slotResult)

	b.scoped(func() { b.stmts(b.Fn.Body) })
	b.jump(b.ret)

	// Deferred calls run on the way out. After a panic, one of them may
	// recover, and then the function returns the current values of its
	// results.
	b.cur = b.ret
	b.runDefers()
	b.emit(&Event{Op: OpReturn, Node: b.Fn})

	b.cur = b.Fail
	b.runDefers()
	if len(b.defers) != 0 {
		unwind := b.newBlock()
		b.Caught = b.newBlock()
		b.branch(b.Fn, unwind, b.Caught)
		b.cur = b.Caught
		b.emit(&Event{Op: OpReturn, Node: b.Fn})
		b.cur = unwind
	}
	b.emit(&Event{Op: OpUnwind, Node: b.Fn})
}

// captured gives each captured variable a place. A closure refers to the
// variable itself, unless nothing assigns the variable once it has a
// value. Then a copy is indistinguishable, and the closure does not
// extend the life of the variable. The compiler does not copy large
// variables.
func (b *builder) captured(ctx Ref) {
	off := int32(0)
	for _, cv := range b.Fn.ClosureVars {
		if !b.byValue(cv) {
			b.captures[cv] = off
			off++
			continue
		}
		id := b.addSlot(&Slot{Name: cv, Kind: slotLocal, words: b.layouts.of(cv.Type())})
		b.names[cv] = id
		dst := b.whole(id)
		if dst.N != 0 {
			b.emit(&Event{Op: OpLoad, Node: cv, Dst: dst, Ptr: ctx, Off: off})
		}
		off += dst.N
	}
	b.context = b.closureLayout(b.Fn)
	if off > maxWords {
		b.unsupported(b.Fn, "closure captures more than %d words", maxWords)
	}
}

func (b *builder) byValue(cv *ir.Name) bool {
	v := cv.Canonical()
	return !v.Addrtaken() && b.uses[v]&useAssigned == 0 && v.Class != ir.PPARAMOUT && v.Type().Size() <= maxCaptureByValue
}

// maxCaptureByValue is the size up to which package escape lets a closure
// copy a variable. TestVariables fails if this one is larger.
const maxCaptureByValue = 128

// closureLayout returns the layout of a closure of fn. It must agree
// with captured.
func (b *builder) closureLayout(fn *ir.Func) *layout {
	var parts []*layout
	for _, cv := range fn.ClosureVars {
		if b.byValue(cv) {
			parts = append(parts, b.layouts.of(cv.Type()))
		} else {
			parts = append(parts, wordLayout(types.NewPtr(cv.Type())))
		}
	}
	return join(parts...)
}

// Slots, temporaries and scopes.

func (b *builder) addSlot(s *Slot) slotID {
	s.variable = noSite
	b.Slots = append(b.Slots, s)
	return slotID(len(b.Slots) - 1)
}

// temp returns a temporary of type t that lasts until the end of the
// current statement. A type without pointers needs none.
func (b *builder) temp(t *types.Type) Ref {
	l := b.layouts.of(t)
	if l.len() == 0 {
		return none
	}
	var id slotID
	if list := b.free[t]; len(list) != 0 {
		id = list[len(list)-1]
		b.free[t] = list[:len(list)-1]
	} else {
		id = b.addSlot(&Slot{Kind: slotTemp, typ: t, words: l})
	}
	b.temps = append(b.temps, id)
	return b.whole(id)
}

func (b *builder) pointerTemp() Ref { return b.temp(types.Types[types.TUNSAFEPTR]) }

// endTemps ends the temporaries created since mark in the current block.
// The caller must have done so on every other path that leaves them.
func (b *builder) endTemps(mark int) {
	b.endSlots(b.temps[mark:])
	b.release(mark)
}

func (b *builder) endSlots(list []slotID) {
	if len(list) != 0 && b.cur != nil {
		b.emit(&Event{Op: OpEnd, Node: b.Fn, Slots: append([]slotID(nil), list...)})
	}
}

// release makes the temporaries created since mark available again.
func (b *builder) release(mark int) {
	for _, id := range b.temps[mark:] {
		t := b.Slots[id].typ
		b.free[t] = append(b.free[t], id)
	}
	b.temps = b.temps[:mark]
}

func (b *builder) scoped(f func()) {
	b.scopes = append(b.scopes, nil)
	f()
	b.endScopes(len(b.scopes) - 1)
	b.scopes = b.scopes[:len(b.scopes)-1]
}

// endScopes ends the variables declared in the scopes from depth inward.
func (b *builder) endScopes(depth int) {
	for i := len(b.scopes) - 1; i >= depth; i-- {
		b.endSlots(b.scopes[i])
	}
}

func (b *builder) declare(n *ir.Name) {
	if ir.IsBlank(n) {
		return
	}
	id, ok := b.names[n]
	if !ok {
		b.unsupported(n, "declaration of %v outside the function's variables", n)
	}
	b.Slots[id].declared = true
	b.emit(&Event{Op: OpDecl, Node: n, Slots: []slotID{id}})
	top := len(b.scopes) - 1
	b.scopes[top] = append(b.scopes[top], id)
}

// Blocks.

func (b *builder) newBlock() *Block {
	blk := &Block{ID: len(b.Blocks)}
	b.Blocks = append(b.Blocks, blk)
	return blk
}

func (b *builder) emit(e *Event) *Event {
	// The zero Ref names slot 0. Only the builder writes events, and it
	// never means that slot by leaving an operand out.
	for _, r := range []*Ref{&e.Dst, &e.Src, &e.Ptr} {
		if *r == (Ref{}) {
			*r = none
		}
	}
	if e.Op != OpAlloc && e.Op != OpAddr {
		e.Site = noSite
	}
	if b.cur == nil {
		// Unreachable code still has to be translated, so that its
		// allocation sites are accounted for.
		b.cur = b.newBlock()
	}
	b.cur.Events = append(b.cur.Events, e)
	return e
}

func (b *builder) check(n ir.Node) { b.emit(&Event{Op: OpCheck, Node: n, Fail: true}) }

func (b *builder) jump(to *Block) {
	if b.cur != nil {
		b.cur.Succs = []*Block{to}
		b.cur = nil
	}
}

func (b *builder) branch(n ir.Node, succs ...*Block) {
	if b.cur == nil {
		b.cur = b.newBlock()
	}
	b.cur.Branch, b.cur.Succs = n, succs
	b.cur = nil
}

// Statements.

func (b *builder) stmts(list ir.Nodes) {
	for _, n := range list {
		b.stmt(n)
	}
}

// block translates a list with a scope of its own.
func (b *builder) block(list ir.Nodes) {
	b.scoped(func() { b.stmts(list) })
}

func (b *builder) stmt(n ir.Node) {
	if n == nil {
		return
	}
	mark := len(b.temps)
	switch n.Op() {
	case ir.OIF:
		b.scoped(func() { b.ifStmt(n.(*ir.IfStmt)) })
	case ir.OFOR:
		b.scoped(func() { b.forStmt(n.(*ir.ForStmt)) })
	case ir.ORANGE:
		b.scoped(func() { b.rangeStmt(n.(*ir.RangeStmt)) })
	case ir.OSWITCH:
		b.scoped(func() { b.switchStmt(n.(*ir.SwitchStmt)) })
	case ir.OSELECT:
		b.scoped(func() { b.selectStmt(n.(*ir.SelectStmt)) })
	default:
		b.stmts(n.Init())
		b.simpleStmt(n)
	}
	b.endTemps(mark)
}

func (b *builder) simpleStmt(n ir.Node) {
	switch n.Op() {
	default:
		b.unsupported(n, "statement %v", n.Op())

	case ir.OINLMARK:
		// No effect.

	case ir.OBLOCK:
		b.block(n.(*ir.BlockStmt).List)

	case ir.ODCL:
		b.declare(n.(*ir.Decl).X)

	case ir.OLABEL:
		blk := b.label(n.(*ir.LabelStmt).Label)
		b.jump(blk)
		b.cur = blk

	case ir.OGOTO:
		// The variables left behind keep their obligations until they
		// are declared again or the function exits.
		b.jump(b.label(n.(*ir.BranchStmt).Label))

	case ir.OBREAK, ir.OCONTINUE:
		b.breakStmt(n.(*ir.BranchStmt))

	case ir.OFALL:
		if b.next == nil {
			b.unsupported(n, "fallthrough outside a switch")
		}
		b.endScopes(b.targets[len(b.targets)-1].depth)
		b.jump(b.next)

	case ir.OAS:
		n := n.(*ir.AssignStmt)
		b.prepare(n.X, n.Y)
		if n.Y == nil {
			b.store(b.place(n.X), none, n)
			break
		}
		p := b.place(n.X)
		b.assign(p, b.value(n.Y), n.Y.Type(), n)

	case ir.OASOP:
		b.assignOp(n.(*ir.AssignOpStmt))

	case ir.OAS2:
		n := n.(*ir.AssignListStmt)
		if len(n.Lhs) != len(n.Rhs) {
			b.unsupported(n, "assignment of %d values to %d variables", len(n.Rhs), len(n.Lhs))
		}
		b.prepare(n.Lhs...)
		b.prepare(n.Rhs...)
		places := b.places(n.Lhs)
		b.assignEach(n, n.Lhs, places, n.Rhs)

	case ir.OAS2FUNC:
		n := n.(*ir.AssignListStmt)
		b.prepare(n.Lhs...)
		call := n.Rhs[0].(*ir.CallExpr)
		b.stmts(call.Init())
		b.prepare(operandsOf(call)...)
		results := b.call(call)
		places := b.places(n.Lhs)
		if len(results) != len(places) {
			b.unsupported(n, "call with %d results assigned to %d variables", len(results), len(places))
		}
		for i, p := range places {
			b.assign(p, results[i], call.Fun.Type().Result(i).Type, n)
		}

	case ir.OAS2DOTTYPE, ir.OAS2MAPR, ir.OAS2RECV:
		n := n.(*ir.AssignListStmt)
		b.prepare(n.Lhs...)
		b.prepare(n.Rhs...)
		v := b.value(n.Rhs[0])
		places := b.places(n.Lhs)
		b.assign(places[0], v, n.Rhs[0].Type(), n)
		b.store(places[1], none, n)

	case ir.ORETURN:
		n := n.(*ir.ReturnStmt)
		if len(n.Results) != 0 {
			if len(n.Results) != len(b.Results) {
				b.unsupported(n, "return of %d values for %d results", len(n.Results), len(b.Results))
			}
			b.prepare(n.Results...)
			names := make([]ir.Node, len(b.Results))
			places := make([]place, len(b.Results))
			for i, f := range b.Fn.Type().Results() {
				names[i] = f.Nname.(*ir.Name)
				places[i] = place{kind: placeFrame, frame: b.Results[i], typ: f.Type}
			}
			b.assignEach(n, names, places, n.Results)
		}
		b.jump(b.ret)

	case ir.OSEND:
		n := n.(*ir.SendStmt)
		b.prepare(n.Chan, n.Value)
		ch := b.value(n.Chan)
		b.send(ch, b.value(n.Value), n)

	case ir.OGO:
		call := b.goCall(n.(*ir.GoDeferStmt))
		b.emit(&Event{Op: OpGo, Node: n, Call: call, Fail: true})

	case ir.ODEFER:
		b.deferStmt(n.(*ir.GoDeferStmt))

	case ir.OCALLFUNC, ir.OCALLINTER:
		b.prepare(operandsOf(n)...)
		b.call(n.(*ir.CallExpr))

	case ir.OCOPY, ir.ODELETE, ir.OCLEAR, ir.OCLOSE, ir.OPANIC, ir.OPRINT, ir.OPRINTLN, ir.ORECOVER, ir.ORECV, ir.OCHECKNIL:
		b.prepare(operandsOf(n)...)
		b.evaluate(n)
	}
}

func (b *builder) label(s *types.Sym) *Block {
	blk := b.labels[s]
	if blk == nil {
		blk = b.newBlock()
		b.labels[s] = blk
	}
	return blk
}

func (b *builder) breakStmt(n *ir.BranchStmt) {
	for i := len(b.targets) - 1; i >= 0; i-- {
		t := &b.targets[i]
		to := t.brk
		if n.Op() == ir.OCONTINUE {
			to = t.cont
		}
		if to == nil || n.Label != nil && n.Label != t.label {
			continue
		}
		b.endScopes(t.depth)
		b.jump(to)
		return
	}
	b.unsupported(n, "%v without an enclosing statement", n.Op())
}

func (b *builder) within(t target, f func()) {
	t.depth = len(b.scopes)
	b.targets = append(b.targets, t)
	f()
	b.targets = b.targets[:len(b.targets)-1]
}

func (b *builder) ifStmt(n *ir.IfStmt) {
	b.stmts(n.Init())
	mark := len(b.temps)
	yes, no, done := b.newBlock(), b.newBlock(), b.newBlock()
	b.cond(n.Cond, yes, no)
	b.arms(mark, func() {
		b.block(n.Body)
		b.jump(done)
	}, yes)
	b.arms(mark, func() {
		b.block(n.Else)
		b.jump(done)
	}, no)
	b.release(mark)
	b.cur = done
}

// arms continues at blk, one of several successors of a branch whose
// operands used the temporaries since mark. They end on entry to each.
func (b *builder) arms(mark int, f func(), blk *Block) {
	b.cur = blk
	b.endSlots(b.temps[mark:])
	f()
}

func (b *builder) forStmt(n *ir.ForStmt) {
	b.stmts(n.Init())
	head, body, post, done := b.newBlock(), b.newBlock(), b.newBlock(), b.newBlock()
	exit := b.newBlock()
	vars := append([]slotID(nil), b.scopes[len(b.scopes)-1]...)
	b.jump(head)

	b.cur = head
	mark := len(b.temps)
	if n.Cond != nil {
		b.cond(n.Cond, body, exit)
	} else {
		b.jump(body)
	}
	b.arms(mark, func() { b.jump(done) }, exit)
	b.arms(mark, func() {
		b.within(target{label: n.Label, brk: done, cont: post}, func() {
			b.block(n.Body)
		})
		b.jump(post)
	}, body)
	b.release(mark)

	b.cur = post
	if n.DistinctVars {
		b.renew(vars, n)
	}
	b.stmt(n.Post)
	b.jump(head)
	b.cur = done
}

// renew gives the next iteration its own copy of the loop variables.
// The difference shows only if something refers to the variable.
func (b *builder) renew(vars []slotID, n ir.Node) {
	for _, id := range vars {
		v := b.Slots[id].Name
		if b.byValue(v) || b.Slots[id].words.len() == 0 && !v.Addrtaken() && b.uses[v]&useAssigned == 0 {
			continue
		}
		mark := len(b.temps)
		t := b.temp(v.Type())
		if t != none {
			b.emit(&Event{Op: OpCopy, Node: n, Dst: t, Src: b.whole(id), Move: true})
		}
		b.emit(&Event{Op: OpDecl, Node: v, Slots: []slotID{id}})
		if t != none {
			b.emit(&Event{Op: OpCopy, Node: n, Dst: b.whole(id), Src: t, Move: true})
		}
		b.endTemps(mark)
	}
}

func (b *builder) rangeStmt(n *ir.RangeStmt) {
	// The initializers declare the iteration variables.
	var vars []*ir.Name
	for _, init := range n.Init() {
		if d, ok := init.(*ir.Decl); ok {
			vars = append(vars, d.X)
		} else {
			b.stmt(init)
		}
	}
	if !n.DistinctVars {
		for _, v := range vars {
			b.declare(v)
		}
	}

	mark := len(b.temps)
	t := n.X.Type()
	elems := t // type whose elements are visited
	if t.IsPtr() && t.Elem().IsArray() {
		elems = t.Elem()
	}
	x := none
	if t.IsArray() && isBlankOrNil(n.Value) {
		// Only the length of the array is needed. Calls still take place.
		b.prepare(n.X)
	} else {
		x = b.snapshot(b.expr(n.X), t, n.X)
	}

	head, body, exit, done := b.newBlock(), b.newBlock(), b.newBlock(), b.newBlock()
	b.jump(head)
	b.cur = head
	if t.IsChan() || t.IsString() || t.IsMap() {
		// Finding out whether there is another element needs the storage,
		// even if the loop has no use for the elements.
		b.examine(x, n)
	}
	b.branch(n, body, exit)

	b.cur = body
	b.within(target{label: n.Label, brk: exit, cont: head}, func() {
		b.scoped(func() {
			if n.DistinctVars {
				for _, v := range vars {
					b.declare(v)
				}
			}
			inner := len(b.temps)
			b.rangeAssign(n, x, elems)
			b.endTemps(inner)
			b.stmts(n.Body)
		})
	})
	b.jump(head)
	b.arms(mark, func() { b.jump(done) }, exit)
	b.release(mark)
	b.cur = done
}

// rangeAssign assigns the iteration values of the next element of x.
func (b *builder) rangeAssign(n *ir.RangeStmt, x Ref, t *types.Type) {
	if t.IsChan() {
		v := b.receive(x, t, n)
		b.prepare(n.Key)
		b.assign(b.place(n.Key), v, t.Elem(), n)
		return
	}
	b.prepare(n.Key, n.Value)
	places := b.places(ir.Nodes{n.Key, n.Value})
	key, val := places[0], places[1]
	load := func(p place, elem *types.Type, off int32) Ref {
		if p.kind == placeBlank {
			return none
		}
		dst := b.temp(elem)
		b.emit(&Event{Op: OpLoad, Node: n, Dst: dst, Ptr: x, Off: off, Fail: n.X.Type().IsPtr(), Index: n})
		return dst
	}
	// Read both values before assigning either, since x may refer to the
	// variable for the key.
	k, v := none, none
	index, elem := types.Types[types.TINT], (*types.Type)(nil)
	switch {
	case t.IsInteger():
		index = t
	case t.IsString():
		elem = types.RuneType
	case t.IsArray() && !n.X.Type().IsPtr():
		elem = t.Elem()
		if val.kind != placeBlank {
			v = b.load(place{kind: placeFrame, frame: x, elem: true, index: n, typ: elem}, n)
		}
	case t.IsSlice(), t.IsArray():
		elem = t.Elem()
		v = load(val, elem, 0)
	case t.IsMap():
		index, elem = t.Key(), t.Elem()
		off := b.layouts.of(index).len()
		if b.layouts.mapEntry(t).mixed {
			off = unknownOffset
		}
		k, v = load(key, index, 0), load(val, elem, off)
	default:
		b.unsupported(n, "range over %v", t)
	}
	b.assign(key, k, index, n)
	b.assign(val, v, elem, n)
}

func (b *builder) switchStmt(n *ir.SwitchStmt) {
	b.stmts(n.Init())
	mark := len(b.temps)
	done, miss := b.newBlock(), b.newBlock()
	bodies := make([]*Block, len(n.Cases))
	for i := range bodies {
		bodies[i] = b.newBlock()
	}

	guard, _ := n.Tag.(*ir.TypeSwitchGuard)
	var tag Ref
	var tagType *types.Type
	switch {
	case guard != nil:
		tagType = guard.X.Type()
		tag = b.snapshot(b.expr(guard.X), tagType, guard.X)
	case n.Tag != nil:
		tagType = n.Tag.Type()
		tag = b.snapshot(b.expr(n.Tag), tagType, n.Tag)
	default:
		tag = none
	}

	// Cases are tried in order. The default is chosen only when all of
	// them have failed, wherever it appears.
	def := done
	for i, cas := range n.Cases {
		b.stmts(cas.Init())
		if len(cas.List) == 0 {
			def = bodies[i]
		}
		for _, x := range cas.List {
			next := b.newBlock()
			switch {
			case guard != nil:
				b.branch(x, bodies[i], next)
			case n.Tag == nil:
				b.cond(x, bodies[i], next)
			default:
				v := b.expr(x)
				b.compare(x, tag, v, tagType, x.Type())
				b.branch(x, bodies[i], next)
			}
			b.cur = next
		}
	}
	b.jump(miss)
	b.cur = miss
	if def == done {
		b.endSlots(b.temps[mark:])
	}
	b.jump(def)

	outer := b.next
	b.within(target{label: n.Label, brk: done}, func() {
		for i, cas := range n.Cases {
			b.next = nil
			if i+1 < len(bodies) {
				b.next = bodies[i+1]
			}
			b.cur = bodies[i]
			b.scoped(func() {
				if cas.Var != nil {
					b.declare(cas.Var)
					b.bindCase(cas, tag, tagType)
				}
				b.endSlots(b.temps[mark:])
				b.stmts(cas.Body)
			})
			b.jump(done)
		}
	})
	b.next = outer
	b.release(mark)
	b.cur = done
}

// bindCase sets the variable of a type switch clause.
func (b *builder) bindCase(cas *ir.CaseClause, tag Ref, tagType *types.Type) {
	v := b.whole(b.names[cas.Var])
	if t := cas.Var.Type(); !t.IsInterface() {
		b.emit(&Event{Op: OpUnbox, Node: cas, Dst: v, Src: tag, Type: t})
		return
	}
	b.copy(v, tag, cas)
}

func (b *builder) selectStmt(n *ir.SelectStmt) {
	b.stmts(n.Init())
	mark := len(b.temps)

	// Channels and values to send are evaluated once, in source order,
	// before a case is chosen.
	type operands struct{ ch, val Ref }
	ops := make([]operands, len(n.Cases))
	recv := func(n *ir.AssignListStmt) *ir.UnaryExpr {
		r, ok := n.Rhs[0].(*ir.UnaryExpr)
		if !ok || r.Op() != ir.ORECV {
			b.unsupported(n, "select case %v", n.Rhs[0].Op())
		}
		return r
	}
	for i, cas := range n.Cases {
		if cas.Comm == nil {
			continue
		}
		switch comm := cas.Comm.(type) {
		case *ir.SendStmt:
			b.stmts(comm.Init())
			ops[i].ch = b.snapshot(b.expr(comm.Chan), comm.Chan.Type(), comm)
			ops[i].val = b.snapshot(b.expr(comm.Value), comm.Value.Type(), comm)
		case *ir.AssignListStmt:
			r := recv(comm)
			b.stmts(r.Init())
			ops[i].ch = b.snapshot(b.expr(r.X), r.X.Type(), comm)
		default:
			b.unsupported(comm, "select case %v", comm.Op())
		}
	}
	bodies := make([]*Block, len(n.Cases))
	for i := range bodies {
		bodies[i] = b.newBlock()
	}
	b.branch(n, bodies...) // no successors if there are no cases

	done := b.newBlock()
	outer := b.next
	b.next = nil
	b.within(target{label: n.Label, brk: done}, func() {
		for i, cas := range n.Cases {
			b.cur = bodies[i]
			b.scoped(func() {
				inner := len(b.temps)
				switch comm := cas.Comm.(type) {
				case *ir.SendStmt:
					b.send(ops[i].ch, ops[i].val, comm)
				case *ir.AssignListStmt:
					// Each variable is assigned by a statement of its own.
					r := recv(comm)
					v := b.receive(ops[i].ch, r.X.Type(), comm)
					b.stmts(comm.Init())
					for k, x := range comm.Lhs {
						b.prepare(x)
						if k == 0 {
							b.assign(b.place(x), v, r.Type(), comm)
						} else {
							b.store(b.place(x), none, comm)
						}
					}
				}
				b.endTemps(inner)
				b.endSlots(b.temps[mark:])
				b.stmts(cas.Body)
			})
			b.jump(done)
		}
	})
	b.next = outer
	b.release(mark)
	b.cur = done
}

// goCall evaluates the operands of a go or defer statement. Ordinary
// compiles have reduced the call to one of a function value without
// operands.
func (b *builder) goCall(n *ir.GoDeferStmt) *Call {
	call, ok := n.Call.(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC && call.Op() != ir.OCALLINTER {
		b.unsupported(n, "%v of %v", n.Op(), n.Call.Op())
	}
	if n.DeferAt != nil || call.DeferAt != nil {
		b.unsupported(n, "defer in the body of a range over a function")
	}
	b.stmts(call.Init())
	b.prepare(operandsOf(call)...)
	return b.operands(call)
}

func (b *builder) deferStmt(n *ir.GoDeferStmt) {
	call := b.goCall(n)
	d := &deferred{node: n, call: new(Call)}
	*d.call = *call
	keep := func(r Ref) Ref {
		if r.N == 0 {
			return r
		}
		id := b.addSlot(&Slot{Kind: slotDefer, words: b.layout(r)})
		// An earlier registration by this statement may be pending.
		b.emit(&Event{Op: OpCopy, Node: n, Dst: b.whole(id), Src: r, Weak: true})
		return b.whole(id)
	}
	d.call.Args = nil
	for _, a := range call.Args {
		d.call.Args = append(d.call.Args, keep(a))
	}
	d.slot = b.addSlot(&Slot{Kind: slotDefer, words: b.layouts.of(types.Types[types.TUNSAFEPTR])})
	b.emit(&Event{Op: OpDefer, Node: n, Dst: b.whole(d.slot), Src: call.Fun, Weak: true})
	if call.Fun.Slot != noSlot {
		d.call.Fun = b.whole(d.slot)
	}
	b.defers = append(b.defers, d)
}

// runDefers runs the registered calls. Which ones are registered, how
// often, and their order depend on the path that led here, so any of
// them may be next.
func (b *builder) runDefers() {
	if len(b.defers) == 0 {
		return
	}
	head := b.newBlock()
	head.Dispatch = true
	b.jump(head)
	for _, d := range b.defers {
		run := b.newBlock()
		head.Succs = append(head.Succs, run)
		b.cur = run
		call := *d.call
		b.emitCall(d.node, &call, nil)
		b.jump(head)
	}
	done := b.newBlock()
	head.Succs = append(head.Succs, done)
	b.cur = done
}
