// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A solver runs the analysis of one function.
//
// Every storage site starts with one owner: the slot that receives its
// address. Responsibility moves with the last use of a slot, into the
// object that a pointer is stored in, and out of the function with a
// result. When an owner is overwritten or goes out of scope, its storage
// can be released there, provided no live slot leads to it any more.
// Any path from a live slot is called a loan. If a loan exists, the
// release has to wait, and a hidden slot of the frame takes over.
type solver struct {
	*heap
	live    *liveness
	resolve resolver

	entry []*state // by block
	event *Event
	after slotSet // slots live after event
	steps int     // work done so far

	// These accumulate over all visits.
	why    []cause  // by object: how it became shared
	lentTo []uint64 // by object: inputs whose storage may refer to it
	hidden []bool   // by object: a callee has stored it in storage that no object describes
	facts  []facts  // by site
	caught bool     // a deferred call may stop a panic
	inMaps bool     // words may refer to the tables of a map
	effect summary

	// These are recorded once the states are final, for the outline.
	noting   bool         // the function may still return after the current step
	stores   []storeTimes // by object
	returned *state       // at any return, or nil if there is none

	// The plan is recorded once the states are final. For each step, and
	// each cell that is responsible for storage, it says which cells the
	// step makes responsible instead, or how the responsibility ends.
	final     bool
	moves     map[ownerKey][]int32
	decisions map[ownerKey]decision
	// unsure has the steps that may also leave the cell responsible, or make
	// one of several others so. That depends on a value at run time. It also
	// has storage in the hidden slot that has to stay there when the step may
	// put more into it. No other part of the plan mentions that.
	unsure map[ownerKey]bool
	// inexact has the steps that make one of several words responsible. The
	// plan does not know which, and names only the first.
	inexact map[ownerKey]bool
}

// A resolver returns the summary of a function. If there is none it
// returns the reason.
type resolver func(*ir.Func) (*summary, cause)

// facts collects what is known about one site.
type facts struct {
	created    bool
	opaque     cause   // why a call result may be new storage without an owner
	mixed      bool    // the call returns new or older storage, and does not say which
	joint      bool    // the call returns new storage that something else may own
	opened     bool    // if the call returns a map in an interface, its tables may be in use without it
	returned   []int32 // the result words that may refer to it
	shared     ir.Node // became shared here
	parked     ir.Node // an owner ended here while a loan was live
	unplaced   ir.Node // no slot of the frame can be responsible from here on
	problem    string  // why it is unplaced
	exclusive  ir.Node // written here while another variable or operand referred to it
	stored     ir.Node // another object became responsible here
	displaced  ir.Node // an earlier instance of a variable remained responsible here
	outlasting ir.Node // here is new storage while an earlier instance still had an owner
	containers []object
	releases   []release
}

// A release is a place where the storage of a site can be released.
type release struct {
	node ir.Node
	exit bool // on leaving the function
	// always means that the owner holds the storage on every path.
	// Otherwise the release depends on a flag or a nil owner.
	always bool
}

type ownerKey struct {
	event *Event
	cell  int32
	obj   object
}

// A decision says what happens to storage whose owner gives it up. The
// first of the listed cells that refers to the storage takes over. If
// none does, the action applies.
type decision struct {
	action action
	cells  []int32
}

type action uint8

const (
	actRelease action = iota // no loan
	actPark                  // keep it in a hidden slot
	actHeap                  // another object is responsible
)

// maxSteps bounds the work spent on one function, counted in events and
// in addresses visited because of an event.
const maxSteps = 64 << 20

// solve analyzes g. It returns nil if that takes too long.
func solve(g *Graph, live *liveness, resolve resolver) *solver {
	v := &solver{
		heap:    newHeap(g),
		live:    live,
		resolve: resolve,
		entry:   make([]*state, len(g.Blocks)),
		facts:   make([]facts, len(g.Sites)),
	}
	v.entry[g.Entry.ID] = v.start()

	untyped := g.Untyped
	work := newWorklist(g)
	work.add(g.Entry)
	for b := work.next(); b != nil; b = work.next() {
		caught := v.caught
		v.block(b, func(to *Block, s *state) {
			if to == g.Caught && !v.caught {
				return
			}
			if v.entry[to.ID] == nil {
				v.entry[to.ID] = s.copy()
				work.add(to)
			} else if v.join(v.entry[to.ID], s) {
				work.add(to)
			}
		})
		if v.steps > maxSteps {
			return nil
		}
		if g.Untyped != untyped {
			// The steps so far have relied on types.
			return solve(g, live, resolve)
		}
		if v.caught && !caught {
			for _, b := range g.Blocks {
				if v.entry[b.ID] != nil && slices.Contains(b.Succs, g.Caught) {
					work.add(b)
				}
			}
		}
	}

	// How an object became shared can depend on facts found later in
	// the same pass, so repeat until nothing changes.
	v.final = true
	returning := v.returning()
	for {
		why, lentTo := slices.Clone(v.why), slices.Clone(v.lentTo)
		v.moves = make(map[ownerKey][]int32)
		v.decisions = make(map[ownerKey]decision)
		v.unsure = make(map[ownerKey]bool)
		v.inexact = make(map[ownerKey]bool)
		v.returned = nil
		for _, b := range g.Blocks {
			if v.entry[b.ID] != nil {
				v.noting = returning[b.ID]
				v.block(b, func(*Block, *state) {})
			}
		}
		if v.steps > maxSteps {
			return nil
		}
		if slices.Equal(why, v.why) && slices.Equal(lentTo, v.lentTo) {
			v.withdraw()
			v.effect.untyped = v.disguises()
			v.effect.inMaps = v.inMaps && v.effect.provides()
			if v.returned != nil {
				v.effect.out = v.outline(v.returned)
			}
			return v
		}
	}
}

// returning reports for each block whether the function may return after it,
// provided that nothing fails there.
func (v *solver) returning() []bool {
	list := make([]bool, len(v.Blocks))
	for changed := true; changed; {
		changed = false
		for _, b := range slices.Backward(v.Blocks) {
			if list[b.ID] || v.entry[b.ID] == nil {
				continue
			}
			if slices.ContainsFunc(b.Events, func(e *Event) bool { return e.Op == OpReturn }) ||
				slices.ContainsFunc(b.Succs, func(s *Block) bool { return list[s.ID] }) {
				list[b.ID], changed = true, true
			}
		}
	}
	return list
}

// start returns the state on entry to the function.
func (v *solver) start() *state {
	s := &state{shared: empty, lent: empty}
	set(&s.cells, v.cells(v.whole(v.Global)).lo, v.of(addrOf(v.global, unknownOffset)))
	input := int32(0)
	for i, r := range v.Inputs {
		v.effect.params = append(v.effect.params, r.N)
		for k, t := range v.types(r) {
			var o object
			if i == 0 && v.context != nil {
				o = v.add(objectInfo{kind: objExternal, words: v.context, site: noSite, input: input, depth: 1})
			} else {
				o = v.reached([2]int32{-1, input}, t, input, 1)
			}
			set(&s.cells, v.cells(r).lo+int32(k), v.of(addrOf(o, 0)))
			input++
		}
	}
	v.effect.inputs = make([]inputEffect, input)
	v.effect.types = v.inputTypes()
	v.effect.recovers = v.Recovers
	for _, r := range v.Results {
		v.effect.results = append(v.effect.results, make([]resultEffect, r.N)...)
	}
	// A variable without a declaration exists from the start.
	for id, slot := range v.Slots {
		if slot.variable != noSite && !slot.declared {
			set(&s.held, int32(id), v.of(heldFrame))
			v.facts[slot.variable].created = true
		}
	}
	return s
}

// A worklist yields blocks in approximate topological order.
type worklist struct {
	order  []int // position by block
	blocks []*Block
	queued []bool // by position
	low    int
}

func newWorklist(g *Graph) *worklist {
	w := &worklist{order: make([]int, len(g.Blocks)), queued: make([]bool, len(g.Blocks))}
	seen := make([]bool, len(g.Blocks))
	var visit func(*Block)
	visit = func(b *Block) {
		if seen[b.ID] {
			return
		}
		seen[b.ID] = true
		for _, s := range b.Succs {
			visit(s)
		}
		w.blocks = append(w.blocks, b)
	}
	visit(g.Fail)
	visit(g.Entry)
	for _, b := range g.Blocks {
		visit(b)
	}
	slices.Reverse(w.blocks)
	for i, b := range w.blocks {
		w.order[b.ID] = i
	}
	return w
}

func (w *worklist) add(b *Block) {
	i := w.order[b.ID]
	w.queued[i] = true
	w.low = min(w.low, i)
}

func (w *worklist) next() *Block {
	for ; w.low < len(w.queued); w.low++ {
		if w.queued[w.low] {
			w.queued[w.low] = false
			return w.blocks[w.low]
		}
	}
	return nil
}

// block applies the events of b to its entry state. It gives up if there have
// been too many steps.
func (v *solver) block(b *Block, flow func(*Block, *state)) {
	v.steps++
	s := v.entry[b.ID].copy()
	for i, e := range b.Events {
		if v.steps++; v.steps > maxSteps {
			return
		}
		v.event, v.after = e, v.live.after[b.ID][i]
		if e.Fail && e.Op != OpCall {
			flow(v.Fail, s)
		}
		v.step(s, e, func(failed *state) { flow(v.Fail, failed) })
	}
	for _, to := range b.Succs {
		flow(to, s)
	}
}

// step applies one event to s. A call reports its state at the point
// where it may fail, after its effects but before it has results.
func (v *solver) step(s *state, e *Event, fail func(*state)) {
	switch e.Op {
	case OpAlloc:
		o := v.create(s, e.Site)
		v.assign(s, e.Dst, []setID{v.of(addrOf(o, 0))}, gone)
		set(&s.held, int32(o), v.of(v.cells(e.Dst).lo))

	case OpAddr:
		v.assign(s, e.Dst, []setID{v.of(addrOf(object(e.Src.Slot), e.Src.Off))}, gone)

	case OpFunc:
		v.assign(s, e.Dst, []setID{v.of(addrOf(v.function(e.Fn), 0))}, gone)

	case OpCopy, OpDefer:
		if e.Dst.N == 0 {
			break
		}
		if e.Dst == e.Src {
			v.noteStore(s, v.cells(e.Dst))
			break
		}
		old := gone
		if e.Weak {
			old = partly
		} else if e.Maybe {
			old = maybe
		}
		vals := v.read(s, e.Src, e.Dst.N)
		moves := v.given(s, e.Src, e.Move)
		v.assign(s, e.Dst, vals, old)
		// Storage that a step creates and moves exists only if the step
		// takes place. If one of several words is read, the others keep
		// what they are responsible for.
		v.move(s, moves, e.Dst, e.Maybe && !e.Move || e.Part || e.Src.N != e.Dst.N)

	case OpShift:
		x := v.shifted(v.read(s, e.Src, 1)[0], e.Off)
		moves := v.given(s, e.Src, false)
		v.assign(s, e.Dst, []setID{x}, gone)
		v.move(s, moves, e.Dst, false)

	case OpUnbox:
		if e.Dst.N != 0 {
			v.unbox(s, e)
		}

	case OpLoad:
		v.synchronize(s, e.Ptr)
		if e.Dst.N != 0 {
			ptrs := v.read(s, e.Ptr, 1)[0]
			vals := v.load(s, ptrs, e.Off, v.types(e.Dst))
			if e.Ptr.N != 0 {
				tables := v.tables(ptrs, v.types(e.Ptr)[0])
				for k := range vals {
					vals[k] = v.union(vals[k], tables)
				}
			}
			v.assign(s, e.Dst, vals, gone)
		}

	case OpStore:
		v.storeEvent(s, e)

	case OpCall:
		v.call(s, e, fail)

	case OpGo:
		for _, r := range append([]Ref{e.Call.Fun}, e.Call.Args...) {
			for _, x := range v.read(s, r, r.N) {
				v.share(s, x, causeGo)
			}
		}

	case OpExpose:
		for _, x := range v.read(s, e.Src, e.Src.N) {
			v.share(s, x, e.Cause)
		}

	case OpDecl:
		id := e.Slots[0]
		v.end(s, id)
		if site := v.Slots[id].variable; site != noSite {
			v.create(s, site)
			set(&s.held, int32(id), v.of(heldFrame))
		}

	case OpEnd:
		for _, id := range e.Slots {
			v.end(s, id)
		}

	case OpReturn, OpUnwind:
		v.exit(s, e)
	}
}

// A span is a range of cells.
type span struct{ lo, hi int32 }

// cells returns the cells of the words that r names.
func (v *solver) cells(r Ref) span {
	if r.N == 0 {
		return span{}
	}
	lo := v.info(object(r.Slot)).base + r.Off
	return span{lo, lo + r.N}
}

// count returns how many words a cell stands for.
func (v *solver) count(cell int32) int64 {
	info := v.info(v.owner[cell])
	return info.words.count[cell-info.base]
}

// read returns the contents of the n words that r stands for. If r
// names a different number of words, their correspondence is not known.
func (v *solver) read(s *state, r Ref, n int32) []setID {
	vals := make([]setID, 0, max(n, r.N))
	lo := v.cells(r).lo
	for k, t := range v.types(r) {
		vals = append(vals, v.word(s, lo+int32(k), t))
	}
	if r.N != n {
		vals = slices.Repeat([]setID{v.merge(vals)}, int(n))
	}
	return vals
}

func (v *solver) merge(vals []setID) setID {
	all := empty
	for _, x := range vals {
		all = v.union(all, x)
	}
	return all
}

// A fate says what a write does to the previous contents of a word.
type fate uint8

const (
	gone   fate = iota // they are replaced
	maybe              // they are replaced, or the write does not take place
	partly             // the word stands for several, and one of them is replaced
)

// assign writes vals to the slot words dst.
func (v *solver) assign(s *state, dst Ref, vals []setID, old fate) {
	if dst.N == 0 {
		return // dst may not have a slot
	}
	v.write(s, v.cells(dst), vals, old)
	// Others may already be able to read the variable.
	v.publish(s, v.of(addrOf(object(dst.Slot), 0)), v.merge(vals))
}

// write replaces the contents of the cells dst, whose words can be
// owners.
func (v *solver) write(s *state, dst span, vals []setID, old fate) {
	for c := dst.lo; c < dst.hi; c++ {
		for _, a := range v.list(v.get(s, c)) {
			o := objectOf(a)
			if !v.holds(s, c, o) {
				continue
			}
			// The new value may be the old one, or part of it.
			var next []int32
			for k, x := range vals {
				if v.member(x, o) {
					next = append(next, dst.lo+int32(k))
				}
			}
			v.giveUp(s, o, c, overwrite{dst, vals}, old, next...)
		}
	}
	v.update(s, dst, vals, old)
}

func (v *solver) update(s *state, dst span, vals []setID, old fate) {
	v.noteStore(s, dst)
	for k, x := range vals {
		c := dst.lo + int32(k)
		if old != gone {
			x = v.union(x, v.get(s, c))
		}
		set(&s.cells, c, x)
	}
}

// A transfer is an object whose owner is a source operand.
type transfer struct {
	obj  object
	cell int32 // the owner
	word int32 // of the operand
}

// given lists the objects whose owner is a word of src, if src gives
// them up. A slot does so when nothing reads it afterwards.
func (v *solver) given(s *state, src Ref, force bool) []transfer {
	if src.N == 0 || !force && (v.after.has(src.Slot) || v.Slots[src.Slot].variable != noSite) {
		return nil
	}
	return v.owned(s, src)
}

func (v *solver) owned(s *state, src Ref) []transfer {
	var list []transfer
	cells := v.cells(src)
	for c := cells.lo; c < cells.hi; c++ {
		for _, a := range v.list(v.get(s, c)) {
			if o := objectOf(a); v.holds(s, c, o) {
				list = append(list, transfer{o, c, c - cells.lo})
			}
		}
	}
	return list
}

// holds reports whether c may be responsible for o.
func (v *solver) holds(s *state, c int32, o object) bool {
	h := at(s.held, int32(o))
	return h != unset && v.has(h, c)
}

// move makes the words of dst responsible for the listed objects. If
// keep is set the previous owners may still be responsible.
func (v *solver) move(s *state, list []transfer, dst Ref, keep bool) {
	for _, t := range list {
		k := t.word
		if k >= dst.N {
			k = 0
		}
		v.rehold(s, t, keep, v.cells(dst).lo+k)
	}
}

func (v *solver) rehold(s *state, t transfer, keep bool, to ...int32) {
	if !v.holds(s, t.cell, t.obj) || len(to) == 0 {
		return
	}
	h := at(s.held, int32(t.obj))
	if !keep {
		h = v.without(h, t.cell)
	}
	set(&s.held, int32(t.obj), v.union(h, v.of(to...)))
	if v.final {
		k := ownerKey{v.event, t.cell, t.obj}
		v.moves[k] = append(v.moves[k], to...)
		if keep || len(to) != 1 {
			v.unsure[k] = true
		}
	}
}

// isVariable reports whether the words of o can be owners, as those of a
// variable are. For the words of other storage, the storage itself is.
func (v *solver) isVariable(o object) bool {
	info := v.info(o)
	return info.kind == objSlot || info.site != noSite && v.Sites[info.site].Kind == siteVariable
}

// single reports whether o stands for one instance of a site. If it
// stands for several, one of them can refer to another.
func (v *solver) single(o object) bool { return !v.info(o).old }

// create makes a new instance of a site the latest one. The previous
// instance joins the older ones, also in the given lists of values.
func (v *solver) create(s *state, site siteID, values ...[]setID) object {
	o, old := v.young[site], v.older[site]
	v.facts[site].created = true
	if at(s.held, int32(o)) == unset {
		return o
	}
	renamed := make(map[setID]setID)
	rename := func(x setID) setID {
		if x <= empty {
			return x
		}
		y, ok := renamed[x]
		if !ok {
			y = x
			if v.member(x, o) {
				list := slices.Clone(v.list(x))
				for i, a := range list {
					if objectOf(a) == o {
						list[i] = addrOf(old, offsetOf(a))
					}
				}
				y = v.of(list...)
			}
			renamed[x] = y
		}
		return y
	}
	for _, list := range append(values, s.cells) {
		for i, x := range list {
			list[i] = rename(x)
		}
	}
	s.shared, s.lent = rename(s.shared), rename(s.lent)
	from, to := v.info(o).base, v.info(old).base
	for k := range v.info(o).words.len() {
		if x := at(s.cells, from+k); x != unset {
			set(&s.cells, to+k, v.union(x, at(s.cells, to+k)))
			s.cells[from+k] = unset
		}
	}
	if v.isVariable(o) {
		for i, h := range s.held {
			for k := range v.info(o).words.len() {
				if h != unset && v.has(h, from+k) {
					h = v.union(v.without(h, from+k), v.of(to+k))
					if f := &v.facts[v.info(object(i)).site]; v.final && f.displaced == nil {
						f.displaced = v.event.Node
					}
				}
			}
			s.held[i] = h
		}
	}
	held := v.union(s.held[o], at(s.held, int32(old)))
	if f := &v.facts[site]; v.final && f.outlasting == nil && held != v.of(notHeld) {
		f.outlasting = v.event.Node
	}
	set(&s.held, int32(old), held)
	s.held[o] = unset
	v.addCause(old, v.cause(o))
	grow(&v.lentTo, int(max(o, old)))
	v.lentTo[old] |= v.lentTo[o]
	grow(&v.hidden, int(max(o, old)))
	v.hidden[old] = v.hidden[old] || v.hidden[o]
	grow(&v.stores, int(max(o, old)))
	v.stores[old].add(v.stores[o])
	return o
}

func grow[T any](list *[]T, i int) {
	for i >= len(*list) {
		*list = append(*list, *new(T))
	}
}

// A loan describes how live slots lead to an object.
type loan struct {
	frame   bool     // from a slot other than a result
	results []int32  // the cells of results that refer to it directly
	via     []object // others that results lead to, and that refer to it
}

func (l loan) exists() bool { return l.frame || len(l.via) != 0 || len(l.results) != 0 }

// An overwrite describes cells that are about to get new contents.
type overwrite struct {
	dst  span
	vals []setID
}

// loaned reports how o can be reached after the current event and w. It
// does not count new contents that refer to o directly.
func (v *solver) loaned(s *state, o object, w overwrite) loan {
	var l loan
	type step struct {
		cell int32
		root bool
	}
	search := func(results bool) {
		seen := make(map[object]bool)
		var work []step
		push := func(p object, root bool) {
			v.steps++
			seen[p] = true
			info := v.info(p)
			for k := range info.words.len() {
				work = append(work, step{info.base + k, root})
			}
		}
		v.after.each(func(id slotID) {
			if (v.Slots[id].Kind == slotResult) == results && id != v.Global {
				push(object(id), true)
			}
		})
		if w.dst.lo < w.dst.hi && v.usedLater(v.owner[w.dst.lo], results) {
			for _, a := range v.list(v.merge(w.vals)) {
				if p := objectOf(a); p != o && !seen[p] && v.followed(p) {
					push(p, false)
				}
			}
		}
		for len(work) != 0 {
			from := work[len(work)-1]
			work = work[:len(work)-1]
			if w.dst.lo <= from.cell && from.cell < w.dst.hi {
				continue
			}
			for _, a := range v.list(v.get(s, from.cell)) {
				p := objectOf(a)
				if p == o {
					switch {
					case !results:
						l.frame = true
						return
					case from.root:
						l.results = append(l.results, from.cell)
					default:
						l.via = append(l.via, v.owner[from.cell])
					}
					if v.single(o) {
						continue // what o refers to does not hold it
					}
				}
				if !seen[p] && v.followed(p) {
					push(p, false)
				}
			}
		}
	}
	search(false)
	if !l.frame {
		search(true)
	}
	return l
}

// followed reports whether p can lead to storage with an owner in this
// function. What global and external storage refers to is shared or lent,
// so it has none.
func (v *solver) followed(p object) bool {
	k := v.info(p).kind
	return k != objGlobal && k != objExternal && k != objFunc
}

// usedLater reports whether the contents of variable or temporary o may
// be used after the current event: by the caller if results is set, and
// by this function otherwise.
func (v *solver) usedLater(o object, results bool) bool {
	if v.info(o).kind != objSlot {
		return !results // an earlier instance of a variable
	}
	slot := v.Slots[o]
	return (slot.Kind == slotResult) == results && (slot.variable != noSite || v.after.has(slotID(o)))
}

func (v *solver) escapes(s *state, o object) bool {
	return v.member(s.shared, o) || v.member(s.lent, o)
}

// giveUp ends the responsibility of owner c for o because of w. The new
// contents of the cells next may refer to o as well. In that case they
// take over.
func (v *solver) giveUp(s *state, o object, c int32, w overwrite, old fate, next ...int32) {
	h := at(s.held, int32(o))
	always := old == gone && len(next) == 0 && len(v.list(h)) == 1
	if old == gone {
		h = v.without(h, c)
	}
	h = v.union(h, v.of(next...))
	site := v.info(o).site
	f := &v.facts[site]
	l := v.loaned(s, o, w)
	var act action
	switch {
	case v.escapes(s, o):
		h, act = v.of(heldHeap), actHeap
	case l.frame || old == partly:
		v.park(s, o, w)
		if v.event.Index == nil && v.info(o).old && c >= firstCell && v.count(c) > 1 {
			v.unplaced(o, "several instances lose their owner at once")
		}
		h, act = v.union(h, v.of(heldParked)), actPark
		if v.final && f.parked == nil {
			f.parked = v.event.Node
		}
	case len(l.via) != 0:
		h, act = v.union(h, v.of(heldHeap)), actHeap
		v.contain(o, l.via...)
	case len(l.results) != 0:
		h, act = v.union(h, v.of(l.results...)), actRelease
		next = append(next, l.results...)
	default:
		h, act = v.union(h, v.of(notHeld)), actRelease
		v.release(site, always)
	}
	set(&s.held, int32(o), h)
	v.decide(o, c, act, next...)
	if v.final && old != gone {
		v.unsure[ownerKey{v.event, c, o}] = true
	}
}

// decide records a decision. If an event decides twice, the more
// cautious action applies.
func (v *solver) decide(o object, c int32, act action, cells ...int32) {
	if v.final {
		k := ownerKey{v.event, c, o}
		d := v.decisions[k]
		v.decisions[k] = decision{max(act, d.action), append(d.cells, cells...)}
	}
}

func (v *solver) release(site siteID, always bool) {
	if !v.final {
		return
	}
	f := &v.facts[site]
	exit := v.event.Op == OpReturn || v.event.Op == OpUnwind
	always = always && !v.Sites[site].maybe
	for i := range f.releases {
		if r := &f.releases[i]; r.node == v.event.Node && r.exit == exit {
			r.always = r.always && always
			return
		}
	}
	f.releases = append(f.releases, release{v.event.Node, exit, always})
}

// contain records that one of containers is responsible for o.
func (v *solver) contain(o object, containers ...object) {
	if !v.final || len(containers) == 0 {
		return
	}
	f := &v.facts[v.info(o).site]
	if f.stored == nil {
		f.stored = v.event.Node
	}
	for _, c := range containers {
		if !slices.Contains(f.containers, c) {
			f.containers = append(f.containers, c)
		}
	}
}

// unplaced records that no slot of the frame can be responsible for o.
func (v *solver) unplaced(o object, why string) {
	if f := &v.facts[v.info(o).site]; v.final && f.unplaced == nil {
		f.unplaced, f.problem = v.event.Node, why
	}
}

// park makes room in the hidden slot of o's site. The slot has room for
// one instance. The one that is there already can be released if nothing
// refers to it any more. It still may stay there, because nothing takes
// its place if o keeps its owner, or does not exist: a call can return
// nil, and the result of a concatenation can be one of its operands.
func (v *solver) park(s *state, o object, w overwrite) {
	site := v.info(o).site
	for _, u := range []object{v.young[site], v.older[site]} {
		if !v.holds(s, heldParked, u) {
			continue
		}
		if u == o && !v.info(o).old {
			// The latest instance cannot be in the way of itself. But if it is
			// there already, it has to stay.
			if v.final {
				v.unsure[ownerKey{v.event, heldParked, u}] = true
			}
			continue
		}
		if u == o || v.loaned(s, u, w).exists() {
			v.unplaced(o, "an earlier instance may still be in use")
			continue
		}
		set(&s.held, int32(u), v.union(at(s.held, int32(u)), v.of(notHeld)))
		v.release(site, false)
		v.decide(u, heldParked, actRelease)
		if v.isVariable(u) {
			v.drop(s, u, maybe)
		}
	}
}

// drop ends the values in the words of a variable.
func (v *solver) drop(s *state, o object, old fate) {
	info := *v.info(o)
	for c := info.base; c < info.base+info.words.len(); c++ {
		for _, a := range v.list(v.get(s, c)) {
			if p := objectOf(a); v.holds(s, c, p) {
				v.giveUp(s, p, c, overwrite{}, old)
			}
		}
		if old == gone {
			set(&s.cells, c, empty)
		}
	}
}

// end ends the scope of a slot.
func (v *solver) end(s *state, id slotID) {
	o := object(id)
	if v.Slots[id].variable != noSite {
		if !v.holds(s, heldFrame, o) {
			return
		}
		v.giveUp(s, o, heldFrame, overwrite{}, gone)
		if at(s.held, int32(o)) != v.of(notHeld) {
			return // the variable outlives its scope, with its contents
		}
	}
	v.drop(s, o, gone)
}

// exit ends every slot except, for a return, the results.
func (v *solver) exit(s *state, e *Event) {
	v.after = newSlotSet(v.Graph)
	if e.Op == OpReturn {
		for _, r := range v.Results {
			if r.N != 0 {
				v.after.add(r.Slot)
			}
		}
	}
	// Variables come first. One that outlives the frame keeps its
	// contents.
	outlives := make(map[object]bool)
	inside := make(map[object]bool) // another object may be responsible
	finish := func(o object) {
		h := at(s.held, int32(o))
		if h == unset {
			return
		}
		if v.escapes(s, o) {
			outlives[o] = true
			return
		}
		l := v.loaned(s, o, overwrite{})
		if h != v.of(notHeld) {
			f := &v.facts[v.info(o).site]
			for _, c := range l.results {
				if w := v.resultWord(c); !slices.Contains(f.returned, w) {
					f.returned = append(f.returned, w)
				}
			}
		}
		for _, c := range v.list(h) {
			act := actRelease
			switch {
			case c == notHeld:
				continue
			case c == heldHeap:
				// The objects that were responsible may end here, while
				// this one has been copied to one that does not.
				inside[o] = true
				v.contain(o, l.via...)
				continue
			case c >= firstCell && outlives[v.owner[c]]:
				// The variable may outlive the frame only because o does.
				v.contain(o, v.owner[c])
				v.contain(o, l.via...)
				act = actHeap
			case len(l.via) != 0:
				v.contain(o, l.via...)
				act = actHeap
			case len(l.results) != 0:
				// The caller takes over.
			default:
				v.release(v.info(o).site, len(v.list(h)) == 1)
			}
			if act != actRelease || len(l.results) != 0 {
				outlives[o] = true
			}
			inside[o] = inside[o] || act == actHeap
			v.decide(o, c, act, l.results...)
		}
	}
	for _, variable := range []bool{true, false} {
		for site := range v.Sites {
			if (v.Sites[site].Kind == siteVariable) == variable {
				finish(v.young[site])
				finish(v.older[site])
			}
		}
	}
	if e.Op == OpReturn {
		v.summarize(s, inside)
		if v.final {
			if v.returned == nil {
				v.returned = s.copy()
			} else {
				v.join(v.returned, s)
			}
		}
	}
}

// resultWord returns the number of the result word that has cell c.
func (v *solver) resultWord(c int32) int32 {
	w := int32(0)
	for _, r := range v.Results {
		if cells := v.cells(r); cells.lo <= c && c < cells.hi {
			return w + c - cells.lo
		}
		w += r.N
	}
	panic("cell of another slot")
}

// Memory.

// locate returns the cells of n words at offset off from address a. If
// it is not known which those are, it returns all cells and false.
func (v *solver) locate(a wordAddr, off, n int32) (cells span, exact bool) {
	info := v.info(objectOf(a))
	base := offsetOf(a)
	if info.words.mixed || base == unknownOffset || off == unknownOffset || base+off+n > info.words.len() {
		return span{info.base, info.base + info.words.len()}, false
	}
	lo := info.base + base + off
	return span{lo, lo + n}, true
}

// load returns the words of the given types at offset off from ptrs.
func (v *solver) load(s *state, ptrs setID, off int32, typs []*types.Type) []setID {
	vals := slices.Repeat([]setID{empty}, len(typs))
	for _, a := range v.list(ptrs) {
		cells, exact := v.locate(a, off, int32(len(typs)))
		for k, t := range typs {
			from := cells
			if exact {
				from = span{cells.lo + int32(k), cells.lo + int32(k) + 1}
			}
			for c := from.lo; c < from.hi; c++ {
				vals[k] = v.union(vals[k], v.word(s, c, t))
			}
		}
	}
	return vals
}

// tables returns the maps among addrs whose tables can be found through a
// word of type t that refers to addrs. The tables are other storage, but they are
// released with the map, so an address in them counts as one of the map. An
// operation on a map does not reveal them. That takes a pointer to the header,
// which only a conversion can provide: here, or in a callee that gets the map in an
// interface.
//
// It may be that the type of storage does not tell whether it is a map. If a call
// returned it in an interface, the function never releases the tables. If it is an
// operand of this function, the tables count as storage behind it. The caller knows
// more, and comes here, too.
func (v *solver) tables(addrs setID, t *types.Type) setID {
	if !t.IsInterface() && !(v.Untyped && mayBePart(t)) {
		return empty
	}
	v.lookInside(addrs)
	var list []wordAddr
	for _, a := range v.list(addrs) {
		o := objectOf(a)
		switch info := v.info(o); {
		case info.typ != nil && info.typ.IsMap():
			list = append(list, addrOf(o, unknownOffset))
		case info.typ == nil && info.kind == objSite && v.Sites[info.site].Type.IsInterface():
			v.facts[info.site].opened = true
		}
	}
	return v.of(list...)
}

// lookInside accounts for the function getting pointers that are found in the
// storage at addrs. If that may be a map, they may lead to its tables. Only an
// untyped function can get them in this way. Any other gets them from a callee,
// whose summary says so.
func (v *solver) lookInside(addrs setID) {
	if !v.Untyped || v.inMaps {
		return
	}
	v.inMaps = slices.ContainsFunc(v.list(addrs), func(a wordAddr) bool {
		switch info := v.info(objectOf(a)); info.kind {
		case objSlot, objFunc:
			return false
		default:
			return info.typ == nil || info.typ.IsMap()
		}
	})
}

// meddle accounts for pointers in external storage being changed by
// somebody else, or in a way that the inputs do not show.
func (v *solver) meddle(s *state) {
	s.lent = v.union(s.lent, v.unknown())
}

// synchronize accounts for a channel operation. When it completes, the
// writes of another goroutine have taken place, unless nobody else has the
// channel.
func (v *solver) synchronize(s *state, ptr Ref) {
	if ptr.N == 0 || !v.types(ptr)[0].IsChan() {
		return
	}
	for _, a := range v.list(v.read(s, ptr, 1)[0]) {
		if o := objectOf(a); !v.followed(o) || v.escapes(s, o) {
			v.meddle(s)
			v.effect.meddles = true
			return
		}
	}
}

func (v *solver) unbox(s *state, e *Event) {
	op := e.Node.Op()
	// If the interface turns out to have another type, it keeps what it is
	// responsible for.
	may := op == ir.ODOTTYPE2 || op == ir.ODYNAMICDOTTYPE2
	if e.Type.IsInterface() {
		moves := v.given(s, e.Src, false)
		v.assign(s, e.Dst, v.read(s, e.Src, e.Dst.N), gone)
		v.move(s, moves, e.Dst, may)
		return
	}
	direct := types.IsDirectIface(e.Type)
	var list []int32
	for _, a := range v.list(v.read(s, e.Src, 1)[0]) {
		info := v.info(objectOf(a))
		isBox := info.kind == objSite && v.Sites[info.site].Kind == siteBox
		if direct && !isBox || !direct && (!isBox || v.Untyped || holds(info.typ, e.Type)) {
			list = append(list, a)
		}
	}
	if !direct {
		v.assign(s, e.Dst, v.load(s, v.of(list...), 0, v.types(e.Dst)), gone)
		return
	}
	// The interface holds the pointer itself.
	x := v.of(list...)
	if e.Type.IsPtr() && !isPointerShape(e.Type) && !v.Untyped {
		x = v.refine(s, x, e.Type.Elem())
	}
	moves := slices.DeleteFunc(v.given(s, e.Src, false), func(t transfer) bool { return !v.member(x, t.obj) })
	v.assign(s, e.Dst, slices.Repeat([]setID{x}, int(e.Dst.N)), gone)
	v.move(s, moves, e.Dst, may)
}

func (v *solver) storeEvent(s *state, e *Event) {
	ptrs := v.read(s, e.Ptr, 1)[0]
	l := v.layout(e.Src)
	if e.Type != nil {
		l = v.layouts.of(e.Type)
	}
	n := l.len()
	vals := v.read(s, e.Src, n)
	var moves []transfer
	if !e.Lend {
		moves = v.owned(s, e.Src)
	}
	v.exclusive(s, e.Ptr.Slot, ptrs)
	v.store(s, ptrs, e.Off, vals, l, e.Weak)
	for _, t := range moves {
		var to []int32
		itself := false
		for _, a := range v.list(ptrs) {
			switch o := objectOf(a); {
			case v.isVariable(o):
				cells, exact := v.locate(a, e.Off, n)
				if exact {
					cells.lo += t.word
				} else if v.final {
					v.inexact[ownerKey{v.event, t.cell, t.obj}] = true
				}
				to = append(to, cells.lo)
			case o == t.obj && v.single(o):
				// It cannot be responsible for itself, so its owner stays the same.
				itself = true
			case v.info(o).kind == objSite || v.info(o).isMadeByCallee():
				v.contain(t.obj, o)
				to = append(to, heldHeap)
			}
		}
		v.rehold(s, t, itself, to...)
	}
	v.synchronize(s, e.Ptr)
}

// store writes vals, a value of layout l, at offset off from ptrs. If elem
// is set, the words there are shared by the elements of an array.
func (v *solver) store(s *state, ptrs setID, off int32, vals []setID, l *layout, elem bool) {
	n := int32(len(vals))
	v.publish(s, ptrs, v.merge(vals))
	for _, a := range v.list(ptrs) {
		o := objectOf(a)
		info := *v.info(o)
		if info.kind == objExternal && info.input >= 0 {
			v.effect.at(info).wrote(n != 0)
		}
		if n == 0 || info.kind == objFunc {
			continue
		}
		if info.kind == objGlobal || info.kind == objExternal && info.input < 0 {
			v.meddle(s) // the caller's storage may be the same
			v.effect.meddles = true
		}
		if info.kind == objGlobal {
			continue
		}
		cells, exact := v.locate(a, off, n)
		written := vals
		if !exact {
			written = slices.Repeat([]setID{v.merge(vals)}, int(cells.hi-cells.lo))
		}
		old := gone
		switch {
		case elem || !exact || info.many || !l.covers(info.words, cells.lo-info.base):
			old = partly
		case len(v.list(ptrs)) != 1 || info.old || info.isMadeByCallee() || info.kind == objExternal && info.depth > 1:
			old = maybe
		}
		if v.isVariable(o) {
			v.write(s, cells, written, old)
		} else {
			v.update(s, cells, written, old)
		}
	}
}

// An audience says who can find what is stored in some objects.
type audience struct {
	causes cause  // anyone, for these reasons
	direct uint64 // the caller, in storage of these inputs
	within uint64 // the caller, in new objects stored there
}

// audience returns who can reach the objects of into.
func (v *solver) audience(s *state, into setID) audience {
	var causes cause
	var direct, within uint64
	for _, a := range v.list(into) {
		o := objectOf(a)
		switch info := v.info(o); {
		case info.kind == objFunc:
			// It has no words.
		case info.kind == objGlobal:
			causes |= causeGlobal
		case v.member(s.shared, o):
			causes |= v.cause(o)
		case info.kind == objExternal:
			direct |= inputBit(info.input)
		case v.member(s.lent, o):
			within |= v.lentTo[o]
		}
	}
	return audience{causes, direct, within}
}

// give makes vals available to who.
func (v *solver) give(s *state, who audience, vals setID) {
	if who.causes != 0 {
		v.share(s, vals, who.causes)
	}
	if who.direct != 0 {
		v.lend(s, vals, who.direct, false)
	}
	if who.within != 0 {
		v.lend(s, vals, who.within, true)
	}
}

// publish accounts for vals being stored in objects of into that others can
// reach.
func (v *solver) publish(s *state, into, vals setID) {
	v.give(s, v.audience(s, into), vals)
}

// exclusive notes writes to storage while a second variable that is not
// its owner refers to it and will be used again. The analysis has no
// objection to that, but the present contract requires that whoever
// writes has the only usable path.
func (v *solver) exclusive(s *state, through slotID, ptrs setID) {
	if !v.final {
		return
	}
	v.after.each(func(id slotID) {
		if id == through || v.Slots[id].Name == nil {
			return
		}
		cells := v.cells(v.whole(id))
		for c := cells.lo; c < cells.hi; c++ {
			for _, a := range v.list(v.get(s, c)) {
				o := objectOf(a)
				if at(s.held, int32(o)) == unset || !v.member(ptrs, o) || v.holds(s, c, o) {
					continue
				}
				if f := &v.facts[v.info(o).site]; f.exclusive == nil {
					f.exclusive = v.event.Node
				}
			}
		}
	})
}

// overlap notes writes by a callee to storage that another of its inputs
// leads to as well. The present contract does not allow that either.
func (v *solver) overlap(s *state, written, other setID) {
	if !v.final {
		return
	}
	for _, a := range v.list(written) {
		o := objectOf(a)
		if at(s.held, int32(o)) == unset || !v.member(other, o) {
			continue
		}
		if f := &v.facts[v.info(o).site]; f.exclusive == nil {
			f.exclusive = v.event.Node
		}
	}
}

// Escape.

func (v *solver) cause(o object) cause {
	if int(o) < len(v.why) {
		return v.why[o]
	}
	return 0
}

func (v *solver) addCause(o object, c cause) {
	grow(&v.why, int(o))
	v.why[o] |= c
}

// share records that anyone may use addrs from now on, and everything
// that can be found there. It looks even into storage that is shared
// already, because that may have got its contents on another path, where
// it is not shared.
func (v *solver) share(s *state, addrs setID, c cause) {
	var found []wordAddr
	seen := make(map[wordAddr]bool)
	opened := make(map[object]bool)
	lent := s.lent
	work := slices.Clone(v.list(addrs))
	for len(work) != 0 {
		a := work[len(work)-1]
		work = work[:len(work)-1]
		v.steps++
		if seen[a] {
			continue
		}
		seen[a] = true
		o := objectOf(a)
		info := *v.info(o)
		if info.kind == objGlobal || info.kind == objFunc {
			continue
		}
		found = append(found, a)
		if opened[o] {
			continue
		}
		opened[o] = true
		v.addCause(o, c)
		if info.kind == objExternal && info.input >= 0 {
			v.effect.at(info).causes |= c
		}
		if info.kind == objExternal || v.member(s.lent, o) {
			// It may refer to storage that was lent earlier.
			work = append(work, v.list(lent)...)
			lent = empty // once is enough
		}
		if at(s.held, int32(o)) != unset {
			set(&s.held, int32(o), v.of(heldHeap))
			if f := &v.facts[info.site]; v.final && f.shared == nil {
				f.shared = v.event.Node
			}
		}
		work = v.contents(s, info, work)
		for _, p := range v.views[o] {
			work = append(work, addrOf(p, unknownOffset))
		}
	}
	s.shared = v.union(s.shared, v.of(found...))
}

// lend records that addrs were stored in storage reached from inputs.
// If within is set, that was in an object that the caller does not know.
// Like share, lend looks even into storage that is lent already.
func (v *solver) lend(s *state, addrs setID, inputs uint64, within bool) {
	type item struct {
		addr   wordAddr
		within bool
	}
	var found []wordAddr
	seen := make(map[item]bool)
	opened := make(map[item]bool)
	var work []item
	add := func(list []wordAddr, within bool) {
		for _, a := range list {
			work = append(work, item{a, within})
		}
	}
	add(v.list(addrs), within)
	for len(work) != 0 {
		it := work[len(work)-1]
		work = work[:len(work)-1]
		v.steps++
		if seen[it] {
			continue
		}
		seen[it] = true
		o := objectOf(it.addr)
		info := *v.info(o)
		found = append(found, it.addr)
		if info.kind == objGlobal || info.kind == objFunc {
			continue
		}
		// The rest is the same for all words of the object.
		whole := item{addrOf(o, unknownOffset), it.within}
		if opened[whole] {
			continue
		}
		opened[whole] = true
		grow(&v.lentTo, int(o))
		v.lentTo[o] |= inputs
		if info.kind == objExternal && info.input >= 0 {
			v.effect.at(info).into |= inputs
			if it.within {
				v.effect.at(info).within |= inputs
			}
		}
		if at(s.held, int32(o)) != unset {
			set(&s.held, int32(o), v.of(heldHeap))
			if f := &v.facts[info.site]; v.final && f.stored == nil {
				f.stored = v.event.Node
			}
		}
		add(v.contents(s, info, nil), it.within || info.kind != objExternal)
	}
	s.lent = v.union(s.lent, v.of(found...))
}

// contents appends the addresses that the words of an object were set
// to. The initial contents of external storage are implied.
func (v *solver) contents(s *state, info objectInfo, list []int32) []int32 {
	for c := info.base; c < info.base+info.words.len(); c++ {
		if x := at(s.cells, c); x != unset {
			list = append(list, v.list(x)...)
		}
	}
	return list
}
