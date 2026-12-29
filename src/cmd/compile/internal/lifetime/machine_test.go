// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"fmt"
	"path/filepath"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A machine executes graphs exactly, along the path that an interpreter
// has taken. At the same time it carries out what the analysis planned
// for storage with an owner in the frame, as generated code would.
//
// The plan is static, and the machine follows it with what generated code
// can know. Each word of the frame has a flag, the tag, that says whether
// it is responsible for the storage it refers to, and there is one hidden
// slot for each site. A tag moves only where the plan says so. The machine
// may compare addresses of objects. In particular it does not know whether
// the result of a call is new. It has to believe the plan, or what the callee
// has told, which is in one place for all functions.
//
// A ledger, which has no influence on what the machine does, checks that
//
//   - no storage is used after its release, or released twice,
//   - nothing is released that somebody else is responsible for,
//   - a released object cannot be reached from outside the function,
//   - every instance is released or handed to the caller by the time the
//     function exits,
//   - the caller has an owner for it, or the report says that it may not,
//     and
//   - the analysis foresaw every point where an owner gives up storage.
type machine struct {
	*world
	plans   map[*ir.Func]*solver
	graphs  map[*ir.Func]*Graph // what to execute, if not the graph of the plan
	choices []choice
	spawned []pointer
	errs    []string
	stats   *planStats
	failed  string // the latest event that panicked
	hand    hand
}

// A hand is what ownhand in package runtime notes: which result words of a
// function are new storage that the caller has to release.
type hand struct {
	fn   *ir.Func
	mask uint64
}

// planStats counts how often each part of a plan was used.
type planStats struct {
	releases, exits, parks, takeovers, returns, acquired, opaque int
	toldNew, toldOld                                             int // results of calls that tell
}

// A tag marks a word that is responsible for the storage it refers to.
type tag struct {
	owned bool
	site  siteID
	num   int32 // which instance of the site, to tell the latest from the others
}

type frame struct {
	*machine
	plan      *solver
	graph     *Graph
	slots     []*memory
	ids       map[*memory]slotID // including earlier instances of variables
	storage   []*memory          // the same, in order
	count     []int32            // instances by site
	parked    map[siteID]parked  // the hidden slots
	mine      []*memory          // for the ledger: storage this frame has been responsible for
	inner     []*memory          // and storage that ends with other storage of the frame
	defers    []registration
	panicking bool
	value     pointer // of the panic
	deferring *frame
	index     map[ir.Node]int32   // of range statements
	chosen    map[ir.Node]*choice // the latest outcome of a step
	args      []pointer
}

type parked struct {
	mem *memory
	tag tag
}

type registration struct {
	run int // the successor of the dispatch block
	fun pointer
}

func (m *machine) errorf(format string, args ...any) {
	m.errs = append(m.errs, fmt.Sprintf(format, args...))
}

// line returns the position of n without the directory.
func line(n ir.Node) string { return filepath.Base(ir.Line(n)) }

// A mismatch means that the graph does not follow the interpreter.
type mismatch string

func (m *machine) decide(n ir.Node) *choice {
	if len(m.choices) == 0 {
		panic(mismatch(fmt.Sprintf("extra decision at %v", line(n))))
	}
	c := &m.choices[0]
	m.choices = m.choices[1:]
	if c.node != n {
		panic(mismatch(fmt.Sprintf("decision about %v at %v instead of %v at %v", n.Op(), line(n), c.node.Op(), line(c.node))))
	}
	return c
}

func (m *machine) call(fn *ir.Func, closure *memory, args [][]pointer, deferring *frame) (results [][]pointer, panicked bool) {
	fn = local(fn)
	plan := m.plans[fn]
	g := plan.Graph
	if m.graphs[fn] != nil {
		g = m.graphs[fn]
	}
	f := &frame{
		machine: m, plan: plan, graph: g, deferring: deferring, ids: make(map[*memory]slotID),
		count: make([]int32, len(plan.Sites)), parked: make(map[siteID]parked),
		index: make(map[ir.Node]int32), chosen: make(map[ir.Node]*choice),
	}
	f.slots = make([]*memory, len(g.Slots))
	for id, s := range g.Slots {
		if s.variable == noSite || !s.declared {
			f.newSlot(slotID(id))
		}
	}
	f.slots[g.Global].words[0] = pointer{mem: m.globals}
	switch {
	case closure == nil:
	case closure.bound:
		receiver := zero(fn.Type().Recv().Type)
		n := 0
		for _, vals := range closure.captures {
			n += copy(receiver[n:], vals)
		}
		args = append([][]pointer{receiver}, args...)
	case len(fn.ClosureVars) != 0:
		args = append([][]pointer{{{mem: closure}}}, args...)
	}
	for i, r := range g.Inputs {
		if r.N != 0 {
			copy(f.slots[r.Slot].words, args[i])
		}
		f.args = append(f.args, args[i]...)
	}

	b := g.Entry
blocks:
	for {
		if m.steps++; m.steps > 100*maxInterpreterSteps {
			panic(mismatch("too many steps"))
		}
		for _, e := range b.Events {
			ok := f.exec(e)
			switch {
			case !ok:
				m.failed = fmt.Sprintf("%v: %s", line(e.Node), g.eventString(e))
				if e.Op != OpCall && e.Node.Op() != ir.OPANIC {
					m.thrown = pointer{} // an error of the run-time system
				}
				f.panicking, f.value = true, m.thrown
				b = g.Fail
				continue blocks
			case e.Op == OpReturn:
				for _, r := range g.Results {
					if r.N == 0 {
						results = append(results, nil)
					} else {
						results = append(results, slices.Clone(f.slots[r.Slot].words))
					}
				}
				f.exit(e, results)
				return results, false
			case e.Op == OpUnwind:
				f.exit(e, nil)
				m.thrown = f.value
				return nil, true
			}
		}
		switch {
		case b.Dispatch && len(f.defers) == 0:
			b = b.Succs[len(b.Succs)-1]
		case b.Dispatch:
			top := f.defers[len(f.defers)-1]
			f.defers = f.defers[:len(f.defers)-1]
			b = b.Succs[top.run]
			if fun := b.Events[0].Call.Fun; fun.N != 0 {
				f.slots[fun.Slot].words[0] = top.fun
			}
		case b.Branch == nil && len(b.Succs) == 1:
			b = b.Succs[0]
		case len(b.Succs) == 0:
			panic(mismatch("execution stops"))
		case b.Branch == ir.Node(fn):
			if f.panicking {
				b = b.Succs[0]
			} else {
				b = b.Succs[1]
			}
		default:
			c := m.decide(b.Branch)
			f.index[b.Branch] = c.n
			switch {
			case b.Branch.Op() == ir.OSELECT:
				b = b.Succs[c.n]
			case c.yes:
				b = b.Succs[0]
			default:
				b = b.Succs[1]
			}
		}
	}
}

// A region is a range of words, each with its number of elements.
type region struct {
	mem   *memory
	word  int32
	n     int32
	lo, d []int32
}

func (g *region) add(lo, d int32) { g.lo, g.d = append(g.lo, lo), append(g.d, d) }

// word returns the value of a single word. An operand that is left out is
// nil.
func (f *frame) word(r Ref) pointer {
	if r.N == 0 {
		return pointer{}
	}
	return f.slots[r.Slot].at(r.Off, 0, 1)[0]
}

// regionOf returns the region that r names, or if part is set, the element
// that the event selects.
func (f *frame) regionOf(e *Event, r Ref, part bool) region {
	if r.N == 0 {
		return region{}
	}
	g := region{mem: f.slots[r.Slot], word: r.Off, n: r.N}
	if g.mem.wide != nil {
		t := e.partType()
		g.word, g.n = g.mem.offsetOf(t), int32(len(shapeOf(t)))
	}
	for k := range g.n {
		lo, d := g.mem.start(g.word+k), g.mem.shape[g.word+k]
		if part {
			i, size := f.element(e)
			d /= size
			lo += i * d
		}
		g.add(lo, d)
	}
	return g
}

// partType returns the type of the value that e reads from, or stores in,
// an object whose words the graph does not tell apart.
func (e *Event) partType() *types.Type {
	switch n := e.Node.(type) {
	case *ir.AssignStmt:
		return n.X.Type()
	case *ir.AssignOpStmt:
		return n.X.Type()
	case *ir.StructKeyExpr:
		return n.Field.Type
	case *ir.AddrExpr:
		return n.X.Type()
	}
	return e.Node.Type()
}

// offsetOf returns the number of the first word of m that belongs to a value of
// type t. The random program uses no other.
func (m *memory) offsetOf(t *types.Type) int32 {
	off, ok := fieldOffset(m.wide, t)
	if !ok {
		panic(mismatch(fmt.Sprintf("no field of type %v in %v", t, m.wide)))
	}
	return off
}

func fieldOffset(outer, t *types.Type) (off int32, ok bool) {
	if types.Identical(outer, t) {
		return 0, true
	}
	if outer.IsStruct() {
		for _, f := range outer.Fields() {
			if k, ok := fieldOffset(f.Type, t); ok {
				return off + k, true
			}
			off += int32(len(shapeOf(f.Type)))
		}
	}
	return 0, false
}

// inLiteral reports whether e sets an element of an array or slice
// literal.
func (e *Event) inLiteral() bool {
	_, ok := e.Index.(*ir.CompLitExpr)
	return ok
}

// element returns the index of the selected array element, and the length
// of the array.
func (f *frame) element(e *Event) (i, size int32) {
	switch n := e.Index.(type) {
	case *ir.CompLitExpr:
		if n.Type().IsArray() {
			return e.Elem, int32(n.Type().NumElem())
		}
		return e.Elem, int32(len(n.List))
	case *ir.IndexExpr:
		return indexes[n], int32(n.X.Type().NumElem())
	case *ir.RangeStmt:
		return f.index[n], int32(n.X.Type().NumElem())
	}
	panic(mismatch(fmt.Sprintf("element selected by %v", e.Index)))
}

// regionAt returns the region of n words that p refers to, in which each word
// has the given number of elements.
func regionAt(p pointer, n int32, d func(k int32) int32) region {
	g := region{mem: p.mem, word: p.off, n: n}
	if int(p.off+n) > len(p.mem.shape) {
		panic(mismatch("access beyond an object"))
	}
	for k := range n {
		g.add(p.mem.start(p.off+k)+p.elem*d(k), d(k))
	}
	return g
}

func (g *region) read() []pointer {
	var vals []pointer
	for k := range g.n {
		vals = append(vals, g.mem.words[g.lo[k]:g.lo[k]+g.d[k]]...)
	}
	return vals
}

// exec performs an event. It reports false if the event panics.
func (f *frame) exec(e *Event) bool {
	switch e.Op {
	case OpAlloc:
		f.count[e.Site]++
		p := f.allocate(e)
		f.write(e, f.regionOf(e, e.Dst, false), []pointer{p})
		if p.mem != nil && f.confined(e.Site) {
			p.mem.site = e.Node
			f.inner = append(f.inner, p.mem)
		}
		if f.tracked(e.Site) {
			t := tag{true, e.Site, f.count[e.Site]}
			f.slots[e.Dst.Slot].tags[f.slots[e.Dst.Slot].start(e.Dst.Off)] = t
			f.take(p.mem, e.Node)
		}

	case OpAddr:
		p := pointer{mem: f.slots[e.Src.Slot], off: e.Src.Off}
		if n, ok := e.Node.(*ir.AddrExpr); ok && p.mem.wide != nil {
			p.off = p.mem.offsetOf(n.X.Type())
		}
		if e.Index != nil {
			p.elem, _ = f.element(e)
		}
		f.write(e, f.regionOf(e, e.Dst, false), []pointer{p})

	case OpFunc:
		fun := &memory{kind: memClosure, fn: e.Fn}
		if fun.fn == nil {
			fun.expr = e.Node.(*ir.SelectorExpr)
		}
		f.write(e, f.regionOf(e, e.Dst, false), []pointer{{mem: fun}})

	case OpCopy, OpDefer:
		f.copyEvent(e)

	case OpShift:
		p := f.word(e.Src)
		if n, ok := e.Index.(*ir.SliceExpr); ok {
			c := f.chosen[n]
			if n.Op() == ir.OSLICEARR {
				p.elem *= int32(n.X.Type().Elem().NumElem())
			}
			p.elem, p.len = p.elem+c.n, c.m
		} else {
			if p.mem == nil {
				return !e.Fail
			}
			if p, ok = f.advance(e, p); !ok {
				return false
			}
			if n, ok := e.Node.(*ir.AddrExpr); ok {
				// The graph does not tell package-level variables apart.
				if v, ok := n.X.(*ir.Name); ok && readOnly(v) != nil {
					p = pointer{mem: staticData(readOnly(v))}
				}
			}
		}
		f.move(e, f.regionOf(e, e.Src, false), f.regionOf(e, e.Dst, false), []pointer{p})

	case OpUnbox:
		if op := e.Node.Op(); (op == ir.ODOTTYPE2 || op == ir.ODYNAMICDOTTYPE2) && !f.decide(e.Node).yes {
			f.write(e, f.regionOf(e, e.Dst, false), zero(e.Type))
			break
		}
		p := f.word(e.Src)
		dst := f.regionOf(e, e.Dst, false)
		switch {
		case types.IsDirectIface(e.Type), e.Type.IsInterface():
			f.move(e, f.regionOf(e, e.Src, false), dst, []pointer{p})
		case p.mem == nil:
			f.write(e, dst, zero(e.Type))
		default:
			f.check(e, p.mem)
			src := regionAt(p, dst.n, func(k int32) int32 { return dst.d[k] })
			vals := src.read()
			f.access(logLoad, p.mem, p.off, p.elem, vals)
			f.write(e, dst, vals)
		}

	case OpLoad:
		return f.loadEvent(e)

	case OpStore:
		return f.storeEvent(e)

	case OpUse:
		p := f.word(e.Ptr)
		if p.mem != nil {
			f.check(e, p.mem)
		}
		if e.Node.Op() == ir.ORANGE && p.mem != nil && p.mem.kind == memMap {
			f.log = append(f.log, logUse, p.mem.id)
		}
		if e.Node.Op() == ir.OCLOSE {
			if p.mem == nil || p.mem.closed {
				return false
			}
			p.mem.closed = true
		}

	case OpCheck:
		switch n := e.Node.(type) {
		case *ir.SliceExpr:
			c := f.decide(n)
			f.chosen[n] = c
			return c.yes
		case *ir.TypeAssertExpr, *ir.DynamicTypeAssertExpr:
			return f.decide(n).yes
		case *ir.ConvExpr:
			if n.Op() == ir.OSLICE2ARRPTR {
				return f.decide(n).yes
			}
		case *ir.SelectorExpr:
			if n.Op() == ir.OMETHVALUE {
				c := f.decide(n)
				f.chosen[n] = c
				return c.yes
			}
		case *ir.UnaryExpr:
			return n.Op() != ir.OPANIC
		}

	case OpExpose:
		if e.Cause == causePanic {
			f.thrown = f.word(e.Src)
		}

	case OpGo:
		fun := pointer{mem: &memory{kind: memClosure}}
		if e.Call.Static != nil {
			fun.mem.fn = e.Call.Static
		} else {
			fun = f.word(e.Call.Fun)
		}
		f.spawned = append(f.spawned, fun)

	case OpCall:
		return f.callEvent(e)

	case OpDecl:
		id := e.Slots[0]
		f.end(e, id)
		if site := f.graph.Slots[id].variable; site != noSite {
			f.count[site]++
		}
		f.newSlot(id)

	case OpEnd:
		for _, id := range e.Slots {
			f.end(e, id)
		}
	}
	return true
}

// allocate creates storage for a site, and returns a pointer to it. The
// result is nil if the step creates none this time.
func (f *frame) allocate(e *Event) pointer {
	site := f.plan.Sites[e.Site]
	switch site.Kind {
	case siteClosure, siteMethodValue:
		m := f.alloc(memClosure, nil, 0)
		m.fn = site.fn
		m.captures = make([][]pointer, site.words.len())
		if site.Kind == siteMethodValue {
			m.bound = true
			if c := f.chosen[e.Node]; c != nil {
				m.fn = c.fn
			} else {
				m.fn = ir.MethodExprName(e.Node).Func
			}
		}
		return pointer{mem: m}
	case siteString:
		c := f.decide(e.Node)
		f.chosen[e.Node] = c
		if !c.yes {
			if c.n != 0 && !site.maybe {
				f.errorf("%v: the plan expects new storage, but there may be none", line(e.Node))
			}
			return pointer{}
		}
		return pointer{mem: f.alloc(memHeap, nil, 0)}
	case siteAppend:
		c := *f.decide(e.Node)
		f.chosen[e.Node] = &c
		if !c.yes {
			return pointer{}
		}
		return pointer{mem: f.alloc(memHeap, site.Type.Elem(), c.room)}
	case siteMake:
		n := e.Node.(*ir.MakeExpr)
		switch n.Op() {
		case ir.OMAKEMAP:
			return pointer{mem: f.table(memMap, n.Type())}
		case ir.OMAKECHAN:
			return pointer{mem: f.table(memChan, n.Type())}
		}
		size := int32(ir.Int64Val(n.Len))
		room := size
		if n.Cap != nil && n.Op() != ir.OMAKESLICECOPY {
			room = int32(ir.Int64Val(n.Cap))
		}
		return pointer{mem: f.alloc(memHeap, site.Type.Elem(), room), len: size}
	case siteLiteral:
		if n, ok := e.Node.(*ir.CompLitExpr); ok {
			if n.Op() == ir.OMAPLIT {
				return pointer{mem: f.mapLit(n)}
			}
			size := int32(len(n.List))
			return pointer{mem: f.alloc(memHeap, site.Type.Elem(), size), len: size}
		}
	}
	return pointer{mem: f.alloc(memHeap, site.Type.Elem(), 1)}
}

// advance applies the offset and index of an access to p. It reports false
// if the index is out of range.
func (f *frame) advance(e *Event, p pointer) (pointer, bool) {
	switch {
	case e.Off != unknownOffset:
		p.off += e.Off
	case p.mem.wide != nil:
		p.off += p.mem.offsetOf(e.partType())
	}
	if e.inLiteral() {
		i, _ := f.element(e)
		p.elem += i
		return p, true
	}
	switch n := e.Index.(type) {
	case nil:
	case *ir.IndexExpr:
		i := indexes[n]
		if n.X.Type().IsArray() {
			p.elem *= int32(n.X.Type().NumElem())
		} else if i >= p.len {
			return p, false
		}
		p.elem += i
	case *ir.RangeStmt:
		if t := n.X.Type(); t.IsPtr() {
			p.elem *= int32(t.Elem().NumElem())
		}
		p.elem += f.index[n]
	default:
		panic(mismatch(fmt.Sprintf("element selected by %v", n.Op())))
	}
	return p, true
}

func (f *frame) copyEvent(e *Event) {
	if e.Op == OpDefer {
		r := registration{run: f.registration(e)}
		if e.Src.N != 0 {
			r.fun = f.slots[e.Src.Slot].words[e.Src.Off]
		}
		f.defers = append(f.defers, r)
	}
	if e.Dst.N == 0 || e.Dst == e.Src {
		return
	}
	// A defer statement that runs again adds to the others.
	dst := f.regionOf(e, e.Dst, e.Weak && e.Index != nil)
	src := f.regionOf(e, e.Src, e.Part && e.Index != nil)
	vals := src.read()
	if e.Src.N == 0 {
		n := int32(0)
		for k := range dst.n {
			n += dst.d[k]
		}
		vals = make([]pointer, n)
		if as, ok := e.Node.(*ir.AssignStmt); ok {
			if p, ok := f.dictionary(as.Y); ok {
				vals = []pointer{p}
			}
		}
	}
	op := e.Node.Op()
	if e.inLiteral() {
		op = ir.OARRAYLIT // the node is the element
	}
	switch op {
	case ir.ORECOVER:
		vals = []pointer{{}}
		if f.deferring != nil && f.deferring.panicking {
			vals[0] = f.deferring.value
			f.deferring.panicking = false
		}
	case ir.OMIN, ir.OMAX:
		if !e.Maybe {
			f.chosen[e.Node] = f.decide(e.Node)
		} else if vals[0].number() != f.chosen[e.Node].n {
			return
		}
	case ir.OAPPEND, ir.OADDSTR, ir.OASOP:
		c := f.chosen[e.Node]
		if e.Maybe && e.Move {
			if vals[0].mem == nil {
				return // the step above has not created anything
			}
		} else if e.Maybe && (c.yes || vals[0].number() != c.n) {
			return
		}
		if e.Node.Op() == ir.OAPPEND {
			c.copied = true
			vals[0].len = c.m
		}
	}
	f.move(e, src, dst, vals)
}

// registration returns the number of the defer statement of e.
func (f *frame) registration(e *Event) int {
	for _, b := range f.graph.Blocks {
		if b.Dispatch {
			for i, s := range b.Succs[:len(b.Succs)-1] {
				if s.Events[0].Node == e.Node {
					return i
				}
			}
		}
	}
	panic(mismatch("defer statement without a dispatch"))
}

// dictionary returns the value of n if n takes the address of a dictionary
// from the dictionary of the function. It is in a word that has the type of a
// number, which the graph leaves out.
func (f *frame) dictionary(n ir.Node) (pointer, bool) {
	conv, ok := n.(*ir.ConvExpr)
	if !ok || !conv.X.Type().IsUintptr() || !conv.Type().IsPtr() {
		return pointer{}, false
	}
	if x, ok := conv.X.(*ir.IndexExpr); ok {
		if all, ok := x.X.(*ir.StarExpr); ok {
			for id, s := range f.graph.Slots {
				if s.Name != nil && ir.Node(s.Name) == all.X && f.slots[id].words[0].mem != nil {
					p := f.slots[id].words[0]
					p.elem = int32(ir.Int64Val(x.Index))
					return pointer{mem: staticData(p.target())}, true
				}
			}
		}
	}
	panic(mismatch(fmt.Sprintf("%v: no dictionary for %v", line(n), n)))
}

func (f *frame) loadEvent(e *Event) bool {
	p := f.word(e.Ptr)
	dst := f.regionOf(e, e.Dst, false)
	none := func() {
		if dst.n != 0 {
			f.write(e, dst, make([]pointer, total(dst.d)))
		}
	}
	if x, ok := e.Index.(*ir.IndexExpr); ok && x.X.Type().IsMap() {
		c := f.decide(x)
		if !c.yes {
			none()
			return c.n != noKey
		}
		f.index[x] = c.n
	}
	switch e.Node.Op() {
	case ir.OCOPY, ir.OMAKESLICECOPY:
		p.bulk = f.decide(e.Node).n
		if p.mem != nil {
			f.check(e, p.mem)
		}
		f.write(e, dst, []pointer{p})
		return true
	case ir.OAPPEND:
		p.bulk = p.len
		f.write(e, dst, []pointer{p})
		return true
	}
	if p.mem == nil {
		none()
		return !e.Fail
	}
	if p.mem == f.globals && dst.n != 0 {
		p.off = globalOffset(f.graph.types(e.Dst)[0])
	}
	f.check(e, p.mem)
	switch p.mem.kind {
	case memClosure:
		var vals []pointer
		for k := range dst.n {
			v := p.mem.captures[e.Off+k]
			if v == nil {
				v = make([]pointer, dst.d[k])
			}
			vals = append(vals, v...)
		}
		f.write(e, dst, vals)
		return true
	case memChan:
		if e.Node.Op() == ir.OLEN {
			return true
		}
		if len(p.mem.entries) == 0 {
			none()
			return true
		}
		q := p.mem.entries[0]
		p.mem.entries = p.mem.entries[1:]
		f.access(logLoad, q, 0, 0, q.words)
		if dst.n != 0 {
			f.write(e, dst, q.words)
		}
		return true
	case memMap:
		if e.Node.Op() == ir.OLEN {
			return true
		}
		i := f.index[e.Index]
		q := pointer{mem: p.mem.entries[i], off: e.Off}
		src := regionAt(q, dst.n, func(k int32) int32 { return dst.d[k] })
		vals := src.read()
		f.access(logLoad, q.mem, q.off, i, vals)
		f.write(e, dst, vals)
		return true
	}
	p, ok := f.advance(e, p)
	if !ok {
		return false
	}
	if dst.n != 0 {
		src := regionAt(p, dst.n, func(k int32) int32 { return dst.d[k] })
		vals := src.read()
		f.access(logLoad, p.mem, p.off, p.elem, vals)
		f.write(e, dst, vals)
	}
	return true
}

func (f *frame) storeEvent(e *Event) bool {
	p := f.word(e.Ptr)
	src := f.regionOf(e, e.Src, false)
	vals := src.read()
	size := func(k int32) int32 { return src.d[k] }
	n := src.n
	if e.Src.N == 0 && e.Type != nil {
		shape := shapeOf(e.Type)
		vals, n = zero(e.Type), int32(len(shape))
		size = func(k int32) int32 { return shape[k] }
	}

	switch e.Node.Op() {
	case ir.OCOPY, ir.OMAKESLICECOPY:
		if n != 0 {
			f.moveElements(e, p, vals[0], 0)
		} else if p.mem != nil {
			f.check(e, p.mem)
		}
		return true
	case ir.OAPPEND:
		c := f.chosen[e.Node]
		switch {
		case !c.copied:
			// The elements of the old array, if there is a new one.
			if p.mem != nil {
				for i := range vals[0].bulk {
					f.check(e, vals[0].mem)
					p.mem.words[i] = vals[0].mem.at(vals[0].off, vals[0].elem+i, 1)[0]
				}
			}
			return true
		case vals[0].bulk != 0:
			f.moveElements(e, p, vals[0], c.n)
			return true
		case p.mem == nil:
			return true // nothing to append
		}
		if e.Node.(*ir.CallExpr).IsDDD {
			// Nothing, or zeros because the slice is one that make returns.
			for i := range c.m - c.n {
				q := p
				q.elem += c.n + i
				f.access(logStore, q.mem, q.off, q.elem, vals)
				f.write(e, regionAt(q, n, size), vals)
			}
			return true
		}
		p.elem += c.n + c.added
		c.added++
	case ir.OCLEAR:
		if p.mem != nil {
			f.check(e, p.mem)
			clear(p.mem.entries)
			for i := range p.len {
				q := p
				q.elem += i
				f.access(logStore, q.mem, q.off, q.elem, []pointer{{}})
				f.write(e, regionAt(q, 1, func(int32) int32 { return 1 }), []pointer{{}})
			}
		}
		return true
	case ir.ODELETE:
		c := f.decide(e.Node)
		if c.yes {
			f.check(e, p.mem)
			p.mem.entries[c.n] = nil
		}
		return c.n != noKey
	}

	mapStore := false
	switch x := e.Index.(type) {
	case *ir.IndexExpr:
		mapStore = x.X.Type().IsMap() && !e.inLiteral()
	case *ir.KeyExpr:
		mapStore = true
	}
	if mapStore {
		return f.storeInMap(e, p, vals)
	}
	if p.mem == nil {
		return !e.Fail
	}
	f.check(e, p.mem)
	switch {
	case p.mem == f.globals:
		p.off = globalOffset(e.Type)
	case p.mem.kind == memClosure:
		// Captures are not part of the program's own accesses.
		for k := range n {
			p.mem.captures[e.Off+k] = vals[:src.d[k]:src.d[k]]
			vals = vals[src.d[k]:]
		}
		return true
	case p.mem.kind == memChan:
		if p.mem.closed {
			return false
		}
		q := f.entry(p.mem)
		if len(vals) != 0 {
			f.access(logStore, q, 0, 0, vals)
		} else {
			f.access(logStore, q, 0, 0, q.words)
		}
		copy(q.words, vals)
		f.dropMoved(e, src)
		return true
	}
	p, ok := f.advance(e, p)
	if !ok {
		return false
	}
	if n != 0 {
		f.access(logStore, p.mem, p.off, p.elem, vals)
		f.move(e, src, regionAt(p, n, size), vals)
	}
	return true
}

// storeInMap adds or changes an entry. There is one event for the key and
// one for the element.
func (f *frame) storeInMap(e *Event, p pointer, vals []pointer) bool {
	if e.Fail {
		c := f.decide(e.Index)
		f.chosen[e.Index] = c
		if p.mem == nil || c.n == noKey {
			return false
		}
		f.check(e, p.mem)
		if !c.yes {
			f.entry(p.mem)
		}
		q := p.mem.entries[c.n]
		key := make([]pointer, p.mem.keyWords())
		copy(key, vals)
		f.access(logStore, q, 0, c.n, key)
		copy(q.words, key)
		return true
	}
	i, k := f.chosen[e.Index].n, p.mem.keyWords()
	q := p.mem.entries[i]
	if len(vals) == 0 {
		vals = make([]pointer, len(q.words)-int(k))
	}
	f.access(logStore, q, k, i, vals)
	copy(q.words[k:], vals)
	return true
}

// moveElements stores the elements that src stands for at position i of
// the slice dst.
func (f *frame) moveElements(e *Event, dst, src pointer, i int32) {
	vals := make([]pointer, src.bulk)
	for k := range src.bulk {
		f.check(e, src.mem)
		vals[k] = src.mem.at(src.off, src.elem+k, 1)[0]
	}
	for k, x := range vals {
		f.check(e, dst.mem)
		q := dst
		q.elem += i + int32(k)
		f.access(logStore, q.mem, q.off, q.elem, []pointer{x})
		f.write(e, regionAt(q, 1, func(int32) int32 { return 1 }), []pointer{x})
	}
}

func (f *frame) callEvent(e *Event) bool {
	f.thrown = pointer{} // in case there is no function to call
	c := e.Call
	var fn *ir.Func
	var closure *memory
	switch {
	case c.Static != nil:
		fn = c.Static
	case c.Iface:
		x := f.decide(e.Node)
		if !x.yes {
			return false
		}
		fn = x.fn
	default:
		p := f.word(c.Fun)
		if p.mem == nil {
			return false
		}
		f.check(e, p.mem)
		if p.mem.kind == memStatic {
			fn = p.function() // a method of a type argument
		} else {
			fn, closure = p.mem.fn, p.mem
		}
	}
	var args [][]pointer
	for i, r := range c.Args {
		g := f.regionOf(e, r, false)
		vals := g.read()
		if n, ok := e.Node.(*ir.CallExpr); ok && r.N == 0 {
			// The receiver of an interface method comes before the others.
			if i -= len(c.Args) - len(n.Args); i >= 0 {
				if p, ok := f.dictionary(n.Args[i]); ok {
					vals = []pointer{p}
				}
			}
		}
		args = append(args, vals)
	}
	if closure != nil && closure.expr != nil {
		if closure.expr.X.Type().IsInterface() {
			fn = f.decide(e.Node).fn
		} else {
			ok := true
			fn = ir.MethodExprName(closure.expr).Func
			if len(args[0]) == 0 {
				args[0] = zero(closure.expr.X.Type()) // a constant
			}
			args[0] = receiver(closure.expr, args[0], func(p pointer, t *types.Type) []pointer {
				if ok = ok && p.mem != nil; !ok {
					return zero(t)
				}
				f.check(e, p.mem)
				vals := read(p, shapeOf(t))
				f.access(logLoad, p.mem, p.off, p.elem, vals)
				return vals
			})
			if !ok {
				return false
			}
		}
		if fn == nil {
			return false
		}
	}
	var deferring *frame
	if _, ok := e.Node.(*ir.GoDeferStmt); ok {
		deferring = f
	}
	var lent []pointer
	for _, r := range c.Lent {
		lent = append(lent, f.word(r))
	}
	results, panicked := f.call(fn, closure, args, deferring)
	for _, p := range lent {
		if p.mem != nil {
			f.check(e, p.mem)
		}
	}
	if panicked {
		return false
	}

	// The analysis assumes a new instance even if there is none.
	for _, sites := range c.Sites {
		for _, site := range sites {
			f.count[site]++
		}
	}
	for i, r := range c.Results {
		if r.N != 0 {
			f.write(e, f.regionOf(e, r, false), results[i])
		}
	}
	word := -1
	for i, r := range c.Results {
		slot := f.slots
		for k, site := range c.Sites[i] {
			word++
			if !f.plan.facts[site].created || !f.tracked(site) {
				continue
			}
			if f.plan.facts[site].told {
				if f.hand.fn != local(fn) || f.hand.mask>>word&1 == 0 {
					f.stats.toldOld++
					continue
				}
				f.stats.toldNew++
			}
			lo := slot[r.Slot].start(r.Off + int32(k))
			for j := range slot[r.Slot].shape[r.Off+int32(k)] {
				slot[r.Slot].tags[lo+j] = tag{true, site, f.count[site]}
				m := slot[r.Slot].words[lo+j].mem
				if m == nil || m.static() {
					continue
				}
				if !m.transit {
					f.errorf("%v: result of a call counts as new but is not", line(e.Node))
				}
				f.stats.acquired++
				m.transit = false
				f.take(m, e.Node)
			}
		}
	}
	for i := range c.Results {
		known := true
		for _, site := range c.Sites[i] {
			known = known && f.plan.facts[site].opaque == 0 && f.tracked(site)
		}
		for _, x := range results[i] {
			if x.mem != nil && x.mem.transit {
				x.mem.transit = false
				f.stats.opaque++
				if known {
					f.errorf("%v: storage from a call has no owner", line(e.Node))
				}
			}
		}
	}
	return true
}

// Carrying out the plan.

// tracked reports whether the analysis promises to release the storage of
// a site.
func (f *frame) tracked(site siteID) bool {
	list, ok := trackedSites[f.plan]
	if !ok {
		list = make([]bool, len(f.plan.Sites))
		for id := range list {
			r := f.plan.report(siteID(id))
			list[id] = r == nil || r.class <= classBounded
		}
		trackedSites[f.plan] = list
	}
	return list[site]
}

var trackedSites = make(map[*solver][]bool)

// confined reports whether the analysis says that the storage of a site
// belongs to other storage that does not outlive the function.
func (f *frame) confined(site siteID) bool {
	seen := make(map[siteID]bool)
	var visit func(site siteID) bool
	visit = func(site siteID) bool {
		if seen[site] {
			return true
		}
		seen[site] = true
		r, facts := f.plan.report(site), &f.plan.facts[site]
		switch {
		case r == nil || r.class <= classBounded:
			return len(facts.returned) == 0
		case r.class != classHeld || len(facts.returned) != 0 || f.plan.lentTo[f.plan.young[site]]|f.plan.lentTo[f.plan.older[site]] != 0:
			return false
		}
		return !slices.ContainsFunc(facts.containers, func(o object) bool {
			info := f.plan.info(o)
			return info.site == noSite || !visit(info.site)
		})
	}
	key := planSite{f.plan, site}
	yes, ok := confinedSites[key]
	if !ok {
		r := f.plan.report(site)
		yes = r != nil && r.class == classHeld && visit(site)
		confinedSites[key] = yes
	}
	return yes
}

type planSite struct {
	plan *solver
	site siteID
}

var confinedSites = make(map[planSite]bool)

// newSlot gives a slot new storage.
func (f *frame) newSlot(id slotID) {
	s := f.graph.Slots[id]
	m := &memory{kind: memVariable, count: 1}
	t := s.typ
	if s.Name != nil {
		t = s.Name.Type()
	}
	if t != nil {
		m.shape = shapeOf(t)
	} else {
		for range s.words.words {
			m.shape = append(m.shape, 1)
		}
	}
	if len(m.shape) > maxWords {
		m.wide = t
	} else if len(m.shape) != int(s.words.len()) {
		panic(mismatch(fmt.Sprintf("slot of type %v has %d words, not %d", s.typ, s.words.len(), len(m.shape))))
	}
	n := total(m.shape)
	m.words, m.tags = make([]pointer, n), make([]tag, n)
	f.slots[id] = m
	f.ids[m] = id
	f.storage = append(f.storage, m)
	if s.variable != noSite {
		m.num = f.count[s.variable]
		if f.tracked(s.variable) {
			m.inFrame = true
			f.take(m, s.Name)
		}
	}
}

// isLocal reports whether m is a slot of this function.
func (f *frame) isLocal(m *memory) bool {
	_, ok := f.ids[m]
	return ok
}

// cell returns the number that the analysis has for a word of a slot.
func (f *frame) cell(m *memory, word int32) int32 {
	id := f.ids[m]
	o := object(id)
	if site := f.graph.Slots[id].variable; site != noSite && m.num != f.count[site] {
		o = f.plan.older[site]
	}
	if m.wide != nil {
		word = 0
	}
	return f.plan.info(o).base + word
}

func (f *frame) object(t tag) object {
	if t.num == f.count[t.site] {
		return f.plan.young[t.site]
	}
	return f.plan.older[t.site]
}

// A handover is a tag on its way between two words.
type handover struct {
	tag     tag
	word    int32
	elem    int32
	to      []int32
	settled bool
}

// move writes vals to dst. The words of src that the plan names give their
// tags to words of dst.
func (f *frame) move(e *Event, src, dst region, vals []pointer) {
	var list []handover
	for k := range src.n {
		for j := range src.d[k] {
			t := &src.mem.tags[src.lo[k]+j]
			if !t.owned {
				continue
			}
			key := ownerKey{e, f.cell(src.mem, src.word+k), f.object(*t)}
			if src.mem.words[src.lo[k]+j].mem == dst.mem && f.plan.unsure[key] {
				continue // an object cannot own itself
			}
			if to, ok := f.plan.moves[key]; ok {
				list = append(list, handover{*t, k, j, to, false})
				*t = tag{}
			}
		}
	}
	f.write(e, dst, vals)
	for _, h := range list {
		if f.isLocal(dst.mem) {
			first := f.cell(dst.mem, dst.word)
			for _, c := range h.to {
				k, n := c-first, dst.n
				if dst.mem.wide != nil {
					n = 1 // the analysis has one word for all
				}
				if k < 0 || k >= n || h.settled {
					continue
				}
				if src.mem.wide != nil || dst.mem.wide != nil {
					k = h.word
				}
				dst.mem.tags[dst.lo[k]+min(h.elem, dst.d[k]-1)] = h.tag
				h.settled = true
			}
		}
		if !h.settled {
			f.errorf("%v: %v: responsibility for %v is given to nobody", line(e.Node), e.Op, f.plan.Sites[h.tag.site].Kind)
		}
	}
}

// dropMoved is for values that go where there are no tags.
func (f *frame) dropMoved(e *Event, src region) {
	for k := range src.n {
		for j := range src.d[k] {
			if t := &src.mem.tags[src.lo[k]+j]; t.owned {
				if _, ok := f.plan.moves[ownerKey{e, f.cell(src.mem, src.word+k), f.object(*t)}]; ok {
					f.errorf("%v: %v: responsibility for %v is given to an object", line(e.Node), e.Op, f.plan.Sites[t.site].Kind)
					*t = tag{}
				}
			}
		}
	}
}

// write replaces the contents of a region.
func (f *frame) write(e *Event, dst region, vals []pointer) {
	if dst.n == 0 {
		return
	}
	type ending struct {
		mem *memory
		tag tag
		key ownerKey
	}
	var list []ending
	for k := range dst.n {
		for j := range dst.d[k] {
			i := dst.lo[k] + j
			if dst.mem.tags != nil && dst.mem.tags[i].owned {
				t := dst.mem.tags[i]
				dst.mem.tags[i] = tag{}
				if !f.isLocal(dst.mem) {
					f.errorf("%v: %v overwrites the owner of storage in another function", line(e.Node), e.Op)
				} else {
					list = append(list, ending{dst.mem.words[i].mem, t, ownerKey{e, f.cell(dst.mem, dst.word+k), f.object(t)}})
				}
			}
		}
		copy(dst.mem.words[dst.lo[k]:dst.lo[k]+dst.d[k]], vals)
		vals = vals[dst.d[k]:]
	}
	for _, x := range list {
		f.giveUp(e, x.mem, x.tag, x.key, dst.mem)
	}
}

// giveUp carries out the plan for m when its owner ends. The new contents
// of near may take over.
func (f *frame) giveUp(e *Event, m *memory, t tag, key ownerKey, near *memory) {
	if m == nil || m.static() {
		return // releasing nothing, or read-only data, has no effect
	}
	d, ok := f.plan.decisions[key]
	if !ok {
		f.errorf("%v: %v: no decision about %v from %v", line(e.Node), e.Op, f.plan.Sites[t.site].Kind, line(f.plan.Sites[t.site].Node))
		return
	}
	if slot, _ := f.successor(m, d.cells, near); slot != nil {
		f.stats.takeovers++
		*slot = t
		return
	}
	switch d.action {
	case actRelease:
		f.stats.releases++
		f.release(e, m)
	case actPark:
		f.stats.parks++
		if old := f.parked[t.site]; old.mem != nil && old.mem != m && old.mem.freed == "" {
			if _, ok := f.plan.decisions[ownerKey{e, heldParked, f.object(old.tag)}]; !ok {
				f.errorf("%v: %v: the hidden slot for %v is in use", line(e.Node), e.Op, f.plan.Sites[t.site].Kind)
			}
			f.release(e, old.mem)
		}
		f.parked[t.site] = parked{m, t}
	}
	// Otherwise the ledger reports a leak.
}

// successor returns the first of the listed cells that refers to m, and its tag,
// or nil if there is none.
func (f *frame) successor(m *memory, cells []int32, near *memory) (*tag, int32) {
	for _, c := range cells {
		o := f.plan.owner[c]
		word := c - f.plan.info(o).base
		var slot *memory
		switch {
		case near != nil && f.isLocal(near) && f.cell(near, word) == c:
			slot = near
		case int(o) < len(f.slots):
			slot = f.slots[o]
		}
		if slot == nil {
			continue
		}
		lo := slot.start(word)
		hi := lo + slot.shape[word]
		if slot.wide != nil {
			hi = int32(len(slot.words))
		}
		for i := lo; i < hi; i++ {
			if slot.words[i].mem == m {
				return &slot.tags[i], c
			}
		}
	}
	return nil, 0
}

func (f *frame) release(e *Event, m *memory) {
	switch {
	case m.freed != "":
		f.errorf("%v: second release of storage from %v", line(e.Node), m.freed)
		return
	case m.owner != f:
		f.errorf("%v: %v releases storage that somebody else is responsible for", line(e.Node), e.Op)
		return
	}
	m.freed = fmt.Sprintf("%v by %v at %v", line(m.site), e.Op, line(e.Node))
	m.owner = nil
	if m.kind == memVariable && e.Op != OpReturn && e.Op != OpUnwind {
		f.drop(e, m)
	}
}

// drop ends the ownership of all words of a slot.
func (f *frame) drop(e *Event, slot *memory) {
	f.eachTag(slot, func(t *tag, word int32, m *memory) {
		old := *t
		*t = tag{}
		f.giveUp(e, m, old, ownerKey{e, f.cell(slot, word), f.object(old)}, nil)
	})
}

// eachTag calls do for the words of a slot that are responsible for
// something.
func (f *frame) eachTag(slot *memory, do func(t *tag, word int32, m *memory)) {
	i := 0
	for w, d := range slot.shape {
		for range d {
			if slot.tags[i].owned {
				do(&slot.tags[i], int32(w), slot.words[i].mem)
			}
			i++
		}
	}
}

func (f *frame) end(e *Event, id slotID) {
	slot := f.slots[id]
	if slot == nil {
		return // not declared yet
	}
	if site := f.graph.Slots[id].variable; site != noSite {
		t := tag{true, site, slot.num}
		key := ownerKey{e, heldFrame, f.object(t)}
		if f.tracked(site) {
			if slot.inFrame {
				slot.inFrame = false
				f.giveUp(e, slot, t, key, nil)
			}
			return
		}
		// The analysis makes no promise about the variable in general, but
		// it may still end here on this path, and its contents with it.
		if d, ok := f.plan.decisions[key]; !ok || d.action != actRelease || len(d.cells) != 0 {
			return
		}
		slot.freed = fmt.Sprintf("%v by %v at %v", line(f.graph.Slots[id].Name), e.Op, line(e.Node))
	}
	f.drop(e, slot)
	clear(slot.words)
}

// exit ends all owners of the frame. If the function signals, it then says which
// results had one.
func (f *frame) exit(e *Event, results [][]pointer) {
	told := uint64(0)
	finish := func(m *memory, cell int32, t tag) {
		if m == nil || m.static() || m.freed != "" && cell == heldParked {
			return
		}
		d, ok := f.plan.decisions[ownerKey{e, cell, f.object(t)}]
		slot, to := f.successor(m, slices.Sorted(slices.Values(d.cells)), nil)
		switch {
		case !ok:
			f.errorf("%v: %v: no decision about %v", line(e.Node), e.Op, f.plan.Sites[t.site].Kind)
		case slot != nil && e.Op == OpReturn:
			f.stats.returns++
			m.owner, m.transit = nil, true
			if w := f.plan.resultWord(to); f.plan.effect.told(w) && f.tracked(t.site) {
				told |= 1 << w
			}
		case d.action == actRelease:
			f.stats.exits++
			f.release(e, m)
		}
	}
	for _, slot := range f.storage {
		f.eachTag(slot, func(t *tag, word int32, m *memory) { finish(m, f.cell(slot, word), *t) })
	}
	for _, slot := range f.storage {
		if slot.inFrame {
			finish(slot, heldFrame, tag{true, f.graph.Slots[f.ids[slot]].variable, slot.num})
		}
	}
	for _, p := range f.parked {
		finish(p.mem, heldParked, p.tag)
	}
	if f.plan.effect.signals && e.Op == OpReturn {
		f.hand = hand{f.plan.Fn, told}
	}

	// The ledger.
	for _, m := range f.mine {
		if m.owner == f {
			f.errorf("%v: storage from %v leaks", line(e.Node), line(m.site))
			m.owner = nil
		}
	}
	// Nothing outside may still refer to what was released.
	seen := make(map[*memory]bool)
	var visit func(list []pointer)
	visit = func(list []pointer) {
		for _, p := range list {
			if p.mem == nil || seen[p.mem] {
				continue
			}
			seen[p.mem] = true
			if p.mem.freed != "" {
				f.errorf("%v: storage from %v can still be reached", line(e.Node), p.mem.freed)
				continue
			}
			visit(p.mem.words)
			for _, vals := range p.mem.captures {
				visit(vals)
			}
			for _, x := range p.mem.entries {
				if x != nil {
					visit(x.words)
				}
			}
		}
	}
	visit(f.globals.words)
	visit(f.args)
	visit(f.spawned)
	if e.Op == OpUnwind {
		visit([]pointer{f.value})
	}
	for _, vals := range results {
		visit(vals)
	}
	for _, m := range f.inner {
		if seen[m] {
			f.errorf("%v: storage from %v can be reached without its container", line(e.Node), line(m.site))
		}
	}
}

// take enters m into the ledger.
func (f *frame) take(m *memory, site ir.Node) {
	if m != nil {
		m.owner, m.site = f, site
		f.mine = append(f.mine, m)
	}
}

func (f *frame) check(e *Event, m *memory) {
	if m.freed != "" {
		f.errorf("%v: %v uses storage from %v", line(e.Node), e.Op, m.freed)
	}
}
