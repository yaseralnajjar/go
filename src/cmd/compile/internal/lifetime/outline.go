// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"slices"

	"cmd/compile/internal/types"
)

// An outline is the part of a summary that describes memory when a function
// returns, as far as the caller can reach it from the operands and results
// of the call: which objects the function has created, what it has stored
// in which word, and which objects others may use from then on.
//
// It says nothing about a call that ends with a panic. For that, and for
// functions without an outline, there are the effects in the summary, which
// hold at any time.
type outline struct {
	objects []outlined
	results [][]wordAddr // the values of each result word
}

// An outlined is an object of an outline. Addresses in an outline refer to
// objects by their position there.
type outlined struct {
	objectInfo

	// cells has the values of each word. For storage from before the call
	// it is nil if the function has not stored anything in the word.
	//
	// Unknown storage as a value stands for what others have, which includes
	// all shared objects, and for storage made by a callee that did not say
	// so. It can be an object that is not marked as shared only if others
	// had that already before the call. A word of a shared object always may
	// refer to unknown storage, even if the list does not say so.
	cells [][]wordAddr

	// If shared is not 0, the function has made the object available to
	// others, for this reason. An object that the function has only stored
	// in an operand is available to others if the operand is.
	shared cause

	stores storeTimes
}

// storeTimes says in which words of an object something was stored after
// others could reach the object. Each word has a bit. A function does not
// know which of its operands lead to the same storage. For storage from before
// the call, the bits take into account only what the function did with this
// object, and not with another one that leads to it.
//
// If the function finds a pointer in storage that others have, and stores
// something there, it does not know in which object. Such a store is not
// recorded here. It can be in any shared object, and the summary says that the
// function meddles.
type storeTimes struct {
	shared uint64 // the function had made the object available
	lent   uint64 // the object was stored in an operand, or in an object that was
}

func (t *storeTimes) add(u storeTimes) {
	t.shared |= u.shared
	t.lent |= u.lent
}

// maxOutline bounds the objects of an outline. A function that needs more
// has none.
const maxOutline = 128

// isMade reports whether info describes storage that did not exist when the
// function was called.
func (info *objectInfo) isMade() bool {
	return info.kind == objSlot || info.kind == objSite || info.isMadeByCallee()
}

// isMadeByCallee reports whether info describes storage created by calls.
// It stands for the storage of all calls that a step of the graph makes.
func (info *objectInfo) isMadeByCallee() bool {
	return info.kind == objInner || info.kind == objMade
}

// isUnknown reports whether info stands for storage that no input leads to.
func (info *objectInfo) isUnknown() bool {
	return info.kind == objGlobal || info.kind == objExternal && info.input < 0
}

// outline describes s, the state at the return of the function. It returns
// nil if that takes too many objects.
func (v *solver) outline(s *state) *outline {
	out := new(outline)
	shared := v.closed(s)
	near := v.near(s, shared)
	// If callees have made and shared an object, and only shared storage refers
	// to it, this function has no part in it. It then counts as unknown storage.
	// Otherwise outlines would collect all that their callees leave behind.
	omit := func(a wordAddr) bool {
		o := objectOf(a)
		return shared[o] != 0 && !near[o] && v.info(o).isMadeByCallee()
	}
	number := make(map[object]int)
	var order []object
	add := func(o object) {
		if _, ok := number[o]; !ok {
			number[o] = len(order)
			order = append(order, o)
		}
	}
	translate := func(x setID) []wordAddr {
		if slices.ContainsFunc(v.list(x), omit) {
			x = v.union(v.of(slices.DeleteFunc(slices.Clone(v.list(x)), omit)...), v.unknown())
		}
		list := make([]wordAddr, 0, len(v.list(x)))
		for _, a := range v.list(x) {
			add(objectOf(a))
			list = append(list, addrOf(object(number[objectOf(a)]), offsetOf(a)))
		}
		return list
	}

	for _, r := range v.Results {
		for _, x := range v.read(s, r, r.N) {
			out.results = append(out.results, translate(x))
		}
	}
	for i, info := range v.objects {
		o := object(i)
		if info.kind == objExternal && info.input >= 0 && (shared[o] != 0 || v.changed(s, info)) {
			add(o)
		}
	}
	for i := 0; i < len(order); i++ {
		if i == maxOutline {
			return nil
		}
		o := order[i]
		d := outlined{objectInfo: *v.info(o), shared: shared[o]}
		if d.site != noSite && v.Sites[d.site].Kind != siteCall {
			d.node = v.Sites[d.site].Node
		}
		if d.kind != objFunc && !d.isUnknown() {
			if int(o) < len(v.stores) {
				d.stores = v.stores[o]
			}
			for k := range d.words.words {
				var cell []wordAddr
				if x := v.contained(s, shared, o, int32(k)); x != unset {
					cell = translate(x)
				}
				d.cells = append(d.cells, cell)
			}
		}
		out.objects = append(out.objects, d)
	}
	return out
}

// contained returns what an outline says about word k of object o, or unset for
// storage from before the call in which the function has not stored anything.
//
// For a shared object, that is only what the function has stored itself.
// Others may have stored something else, but whoever reads the word has to
// expect that anyway. For the same reason, a word that may refer to unknown
// storage need not say which shared objects it may refer to.
func (v *solver) contained(s *state, shared map[object]cause, o object, k int32) setID {
	info := *v.info(o)
	c := info.base + k
	var x setID
	switch {
	case !info.isMade():
		x = at(s.cells, c)
	case shared[o] != 0:
		x = v.get(s, c)
	default:
		x = v.word(s, c, info.words.words[k])
	}
	if x == unset || !slices.ContainsFunc(v.list(x), func(a wordAddr) bool { return v.info(objectOf(a)).isUnknown() }) {
		return x
	}
	return v.of(slices.DeleteFunc(slices.Clone(v.list(x)), func(a wordAddr) bool { return shared[objectOf(a)] != 0 })...)
}

// near returns the objects that the results, or storage that is not shared,
// refer to.
func (v *solver) near(s *state, shared map[object]cause) map[object]bool {
	near := make(map[object]bool)
	var work []object
	add := func(x setID) {
		for _, a := range v.list(x) {
			if o := objectOf(a); !near[o] {
				near[o] = true
				work = append(work, o)
			}
		}
	}
	for _, r := range v.Results {
		for _, x := range v.read(s, r, r.N) {
			add(x)
		}
	}
	for i, info := range v.objects {
		if info.kind == objExternal && info.input >= 0 {
			work = append(work, object(i))
		}
	}
	for len(work) != 0 {
		o := work[len(work)-1]
		work = work[:len(work)-1]
		info := *v.info(o)
		if shared[o] != 0 || info.kind == objFunc || info.isUnknown() {
			continue
		}
		for k := range info.words.words {
			if x := v.contained(s, shared, o, int32(k)); x != unset {
				add(x)
			}
		}
	}
	return near
}

// closed returns the shared objects and all that they refer to, with the
// reasons. The state does not always have the latter: if an object is shared
// on one path, and refers to another one only on a different path, then no
// execution shares the other one. An outline does not tell paths apart, so
// whoever reads it has to expect that.
//
// Hidden objects count as shared too. Something in the outline leads to them
// that the outline can only call unknown storage.
func (v *solver) closed(s *state) map[object]cause {
	shared := make(map[object]cause)
	var work []object
	add := func(addrs setID, why func(object) cause) {
		for _, a := range v.list(addrs) {
			o := objectOf(a)
			if info := v.info(o); shared[o] == 0 && info.kind != objFunc && !info.isUnknown() {
				shared[o] = why(o)
				work = append(work, o)
			}
		}
	}
	add(s.shared, v.cause)
	for o, hidden := range v.hidden {
		if hidden {
			add(v.of(addrOf(object(o), unknownOffset)), func(object) cause { return causeStored })
		}
	}
	for len(work) != 0 {
		o := work[len(work)-1]
		work = work[:len(work)-1]
		info := v.info(o)
		for c := info.base; c < info.base+info.words.len(); c++ {
			if x := at(s.cells, c); x != unset {
				add(x, func(object) cause { return shared[o] })
			}
		}
	}
	return shared
}

// changed reports whether something was stored in an object.
func (v *solver) changed(s *state, info objectInfo) bool {
	for c := info.base; c < info.base+info.words.len(); c++ {
		if at(s.cells, c) != unset {
			return true
		}
	}
	return false
}

// noteStore records that something is about to be stored in cells, which
// belong to one object.
func (v *solver) noteStore(s *state, cells span) {
	if !v.noting || cells.lo == cells.hi {
		return
	}
	o := v.owner[cells.lo]
	base := v.info(o).base
	for c := cells.lo; c < cells.hi; c++ {
		var when storeTimes
		if v.member(s.shared, o) {
			when.shared = 1 << (c - base)
		}
		if v.member(s.lent, o) {
			when.lent = 1 << (c - base)
		}
		grow(&v.stores, int(o))
		v.stores[o].add(when)
	}
}

// noteStoresIn records stores in any word of the objects in addrs.
func (v *solver) noteStoresIn(s *state, addrs setID) {
	for _, a := range v.list(addrs) {
		if info := v.info(objectOf(a)); info.kind != objFunc && !info.isUnknown() {
			v.noteStore(s, span{info.base, info.base + info.words.len()})
		}
	}
}

// view returns the object that stands for o, external storage of unknown
// type, in case its type is t. Like any two external objects, the two may be
// the same storage.
func (h *heap) view(o object, t *types.Type) object {
	for _, p := range h.views[o] {
		if types.Identical(h.info(p).typ, t) {
			return p
		}
	}
	info := *h.info(o)
	info.typ, info.words = t, h.layouts.of(t)
	p := h.add(info)
	h.views[o] = append(h.views[o], p)
	return p
}

// refine returns what the addresses in x mean for a pointer to type t that
// was found in an interface. Storage that cannot contain a t is not possible,
// except that a t without pointers may be a disguise: see canRefer.
func (v *solver) refine(s *state, x setID, t *types.Type) setID {
	var list []wordAddr
	for _, a := range v.list(x) {
		o := objectOf(a)
		info := v.info(o)
		if hasPointers(t) && !holds(info.typ, t) {
			continue
		}
		if info.typ == nil && info.kind == objExternal && info.input >= 0 && info.depth < maxDepth {
			p := v.view(o, t)
			if v.member(s.shared, o) && !v.member(s.shared, p) {
				v.share(s, v.of(addrOf(p, unknownOffset)), v.cause(o))
			}
			a = addrOf(p, 0)
		}
		list = append(list, a)
	}
	return v.of(list...)
}

// shifted returns the addresses off words after those in x.
func (h *heap) shifted(x setID, off int32) setID {
	list := slices.Clone(h.list(x))
	for i, a := range list {
		k := offsetOf(a)
		if k == unknownOffset || off == unknownOffset || k+off > maxWords {
			k = unknownOffset
		} else {
			k += off
		}
		list[i] = addrOf(objectOf(a), k)
	}
	return h.of(list...)
}

// inputTypes returns the types of the storage that the words of the inputs
// refer to, or nil where the type of the input does not tell.
func (g *Graph) inputTypes() []*types.Type {
	var list []*types.Type
	for _, r := range g.Inputs {
		for _, t := range g.types(r) {
			list = append(list, storageType(t))
		}
	}
	return list
}

// A madeKey names storage created by a callee: object n of its outline, at
// one call.
type madeKey struct {
	call *Call
	out  *outline
	n    int
}

// made returns the object for storage that a callee created.
func (h *heap) made(key madeKey) object {
	o, ok := h.callees[key]
	if !ok {
		info := key.out.objects[key.n].objectInfo
		info.kind, info.site, info.old = objMade, noSite, false
		o = h.add(info)
		h.callees[key] = o
	}
	return o
}

// outlined reports whether the outlines of callees describe all that a call
// does before it returns. They do not if a callee has none, or calls
// functions that this function has provided, unless those are public. Others
// may run a public function at any time, and all that it can change is known
// to be theirs, so it makes no difference that the callee runs it too.
//
// An outline takes for granted that operands of different types refer to
// different storage. In an untyped function that need not be so.
func (v *solver) outlined(s *state, callees []*callee, called setID) bool {
	if v.Untyped || called != empty || len(callees) == 0 {
		return false
	}
	for _, f := range callees {
		if f.sum.out == nil {
			return false
		}
		for i, in := range f.sum.inputs {
			for level, x := range [2]setID{f.vals[i], f.deep[i]} {
				if !in[level].called {
					continue
				}
				external := func(a wordAddr) bool { return !v.info(objectOf(a)).isMade() }
				provided := v.of(slices.DeleteFunc(slices.Clone(v.list(v.functions(x))), external)...)
				if provided == empty {
					continue
				}
				if !v.public(s, provided) {
					return false
				}
				v.effect.meddles = true
				v.meddle(s)
			}
		}
	}
	return true
}

// public reports whether others can reach the storage at addrs and all that
// it leads to.
func (v *solver) public(s *state, addrs setID) bool {
	return !slices.ContainsFunc(v.list(v.union(addrs, v.behind(s, addrs))), func(a wordAddr) bool {
		o := objectOf(a)
		info := v.info(o)
		return info.kind != objFunc && !info.isUnknown() && !v.member(s.shared, o)
	})
}

// A binding relates the objects of the outline of a callee to those of the
// caller.
type binding struct {
	*solver
	s     *state
	out   *outline
	start []setID // where each object of the outline may start
}

// settle brings about the state after the return of f, one of n functions
// that c may run.
func (v *solver) settle(s *state, c *Call, f *callee, n int) *binding {
	b := &binding{solver: v, s: s, out: f.sum.out}
	b.bind(c, f)

	// The outline names what the callee has read as of its entry. So find
	// all values before changing anything.
	var vals [][]setID
	writers := make(map[object]int)
	for i := range b.out.objects {
		from := &b.out.objects[i]
		cells := make([]setID, len(from.cells))
		for k, cell := range from.cells {
			if cell != nil {
				cells[k] = b.values(cell, from.words.words[k])
			}
		}
		vals = append(vals, cells)
		if v.changedBy(from) {
			seen := make(map[object]bool)
			for _, a := range v.list(b.start[i]) {
				seen[objectOf(a)] = true
			}
			for o := range seen {
				writers[o]++
			}
		}
	}
	if f.sum.meddles {
		v.effect.meddles = true
		v.meddle(s)
	}
	stored := make(map[object]setID)
	var changed []object
	for i, cells := range vals {
		for k, x := range cells {
			if x == unset {
				continue
			}
			start := v.list(b.start[i])
			for _, a := range start {
				exact := n == 1 && len(start) == 1 && writers[objectOf(a)] == 1
				b.put(a, &b.out.objects[i], int32(k), x, exact)
				o := objectOf(a)
				old, ok := stored[o]
				if !ok {
					old = empty
					changed = append(changed, o)
				}
				stored[o] = v.union(old, x)
			}
		}
	}
	// Once all stores are in place, others can follow them. It is enough to
	// do that once for all objects that the same others can reach.
	given := make(map[audience]setID)
	var audiences []audience
	for _, o := range changed {
		who := v.audience(s, v.of(addrOf(o, 0)))
		old, ok := given[who]
		if !ok {
			old = empty
			audiences = append(audiences, who)
		}
		given[who] = v.union(old, stored[o])
	}
	for _, who := range audiences {
		v.give(s, who, given[who])
	}
	for i := range b.out.objects {
		if why := b.out.objects[i].shared; why != 0 {
			v.share(s, v.anywhere(b.start[i]), why)
		}
	}
	if v.noting {
		b.noteStores(f)
	}
	return b
}

// available reports which objects others can reach when the function returns,
// provided that they can reach all operands.
func (out *outline) available() []bool {
	list := make([]bool, len(out.objects))
	var visit func(cells [][]wordAddr)
	visit = func(cells [][]wordAddr) {
		for _, a := range slices.Concat(cells...) {
			if o := objectOf(a); !list[o] {
				list[o] = true
				visit(out.objects[o].cells)
			}
		}
	}
	for i := range out.objects {
		if d := &out.objects[i]; d.shared != 0 {
			list[i] = true
			visit(d.cells)
		} else if d.kind == objExternal {
			visit(d.cells)
		}
	}
	return list
}

// noteStores finds out which stores of the callee came after others could
// reach the object, from the point of view of the caller. Storing an object in
// an operand makes it available if others already had the operand. The callee
// also did not know if something it stored in can be reached from another
// operand that it had made available.
func (b *binding) noteStores(f *callee) {
	known := make([]setID, len(b.start)) // storage that others can reach through each object
	for i, ok := range b.out.available() {
		known[i] = empty
		if from := &b.out.objects[i]; ok && from.kind == objExternal && !from.isUnknown() {
			x := b.union(b.start[i], f.deep[from.input])
			known[i] = b.union(x, b.behind(b.s, x))
		}
	}
	for i, start := range b.start {
		from := &b.out.objects[i]
		others := empty
		if from.kind == objExternal {
			for j, x := range known {
				if j != i {
					others = b.union(others, x)
				}
			}
		}
		for _, a := range b.list(start) {
			b.noteLate(a, from, b.member(others, objectOf(a)))
		}
	}
}

// noteLate records the stores in one object, which starts at a. If alias is
// set, any of them may have come after others could reach it.
func (b *binding) noteLate(a wordAddr, from *outlined, alias bool) {
	o := objectOf(a)
	grow(&b.stores, int(o))
	for k, cell := range from.cells {
		if cell == nil {
			continue
		}
		shared := from.stores.shared>>k&1 != 0
		lent := alias || from.stores.lent>>k&1 != 0
		word := int32(k)
		if from.words.mixed {
			word = unknownOffset
		}
		cells, _ := b.locate(a, word, 1)
		for c := cells.lo; c < cells.hi; c++ {
			bit := uint64(1) << (c - b.info(o).base)
			if shared || lent && b.member(b.s.shared, o) {
				b.stores[o].shared |= bit
			}
			if lent && b.member(b.s.lent, o) {
				b.stores[o].lent |= bit
			}
		}
	}
}

func (v *solver) changedBy(from *outlined) bool {
	return slices.ContainsFunc(from.cells, func(cell []wordAddr) bool { return cell != nil })
}

// bind finds where the objects of the outline start.
func (b *binding) bind(c *Call, f *callee) {
	// The caller has an object of its own for a new result.
	results := make(map[object]object)
	sites := slices.Concat(c.Sites...)
	for w, list := range b.out.results {
		for _, a := range list {
			o := objectOf(a)
			if _, ok := results[o]; !ok && f.sum.results[w].fresh && b.out.objects[o].isMade() {
				results[o] = b.young[sites[w]]
			}
		}
	}
	for i := range b.out.objects {
		from := &b.out.objects[i]
		x := empty
		switch {
		case from.kind == objFunc:
			x = b.of(addrOf(b.function(from.fn), 0))
		case from.isUnknown():
			// See values.
		case from.isMade():
			o, ok := results[object(i)]
			if !ok {
				o = b.made(madeKey{c, b.out, i})
			}
			off := int32(0)
			if b.info(o).words.len() != from.words.len() {
				off = unknownOffset // the result refers to a part
			}
			x = b.of(addrOf(o, off))
		case from.depth == 1:
			x = f.vals[from.input]
			if from.typ != nil && f.sum.types[from.input] == nil && !b.Untyped {
				x = b.refine(b.s, x, from.typ)
			}
		default:
			x = b.anywhere(f.deep[from.input])
		}
		b.start = append(b.start, x)
	}
}

// values translates the addresses in a word of type t.
func (b *binding) values(list []wordAddr, t *types.Type) setID {
	x := empty
	for _, a := range list {
		o := objectOf(a)
		from := &b.out.objects[o]
		if !from.isUnknown() {
			x = b.union(x, b.shifted(b.start[o], offsetOf(a)))
			continue
		}
		x = b.union(x, b.union(b.unknown(), b.escaped(b.s, t)))
		if from.input == returnedInput {
			x = b.union(x, b.of(addrOf(b.deepest(returnedInput), unknownOffset)))
		}
	}
	return x
}

// put accounts for vals being stored in word k of an object that starts at
// a, except that others may find them there. If exact is set, the callee did
// that and nothing else to the word.
func (b *binding) put(a wordAddr, from *outlined, k int32, vals setID, exact bool) {
	o := objectOf(a)
	info := *b.info(o)
	if info.kind == objFunc {
		return
	}
	if info.isUnknown() {
		b.effect.meddles = true
		b.meddle(b.s)
		return
	}
	if from.words.mixed {
		k = unknownOffset
	}
	cells, known := b.locate(a, k, 1)
	// What is a variable to the callee may be one of many elements here.
	whole := known && from.words.count[k] == info.words.count[cells.lo-info.base]
	old := partly
	if exact && whole && !info.many && !info.old && !info.isMadeByCallee() && !b.isVariable(o) && info.depth < maxDepth {
		old = gone
	}
	for c := cells.lo; c < cells.hi; c++ {
		if b.isVariable(o) {
			for _, p := range b.list(b.get(b.s, c)) {
				if p := objectOf(p); b.holds(b.s, c, p) {
					b.unplaced(p, "a callee may overwrite its owner")
				}
			}
		}
		b.update(b.s, span{c, c + 1}, []setID{vals}, old)
	}
	switch {
	case info.kind == objExternal:
		b.effect.at(info).wrote(true)
	case !b.isVariable(o):
		b.retain(b.s, vals, o)
	}
}
