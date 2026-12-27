// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"math/bits"
	"slices"

	"cmd/compile/internal/escape"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A cause is a set of ways in which storage gets beyond every owner that
// the analysis can name.
type cause uint32

const (
	causeGlobal cause = 1 << iota
	causeGo
	causeDynamic
	causeImported
	causeRecursive
	causeNotAnalyzed
	causeNoBody
	causeStored
	causePanic
	causeAddress
	causeUnowned
	numCauses = iota
)

var causeNames = [numCauses]string{
	"stored in a package-level variable",
	"passed to a goroutine",
	"passed to a call of unknown target",
	"may be kept by an imported function",
	"passed to a recursive call",
	"passed to a function that is not analyzed",
	"passed to a function without a Go body",
	"stored in an object of unknown origin",
	"used as a panic value",
	"converted to an integer",
	"returned by a call that does not say who owns it",
}

// A summary describes what a function does with its inputs and where its
// results come from, as far as callers have to know. Inputs are numbered
// by word: the context of a closure, then the parameters in order.
type summary struct {
	params  []int32 // words of each parameter
	inputs  []inputEffect
	results []resultEffect // by word

	types []*types.Type // of the storage each input refers to, if its own type tells
	out   *outline      // or nil

	// If opaque is set, nothing says whether the results are new storage
	// that the caller would have to release, for this reason.
	opaque cause

	// If untyped is set, the caller may get pointers to storage of another
	// type than theirs: as results, or in storage that the inputs lead to.
	untyped bool

	// If inMaps is set, these pointers may refer to the tables of a map, whatever
	// their type is.
	inMaps bool

	// If meddles is set, pointers may change in storage that existed
	// before the call and that the inputs do not lead to. The function may
	// also have waited for another goroutine to do that.
	meddles bool

	// If recovers is not set, the function does not stop a panic when it runs
	// as a deferred call.
	recovers bool
}

// An inputEffect describes separately what happens to the storage that
// an input refers to, and to storage reached from there.
type inputEffect [2]effect

type effect struct {
	causes  cause  // it becomes shared
	into    uint64 // it is stored in storage reached from these inputs
	within  uint64 // the same, but in a new object that is stored there
	written bool   // its contents change
	linked  bool   // so do the pointers in it
	called  bool   // it is a function that may be called
}

func (e *effect) add(o *effect) {
	e.causes |= o.causes
	e.into |= o.into
	e.within |= o.within
	e.written = e.written || o.written
	e.linked = e.linked || o.linked
	e.called = e.called || o.called
}

func (e *effect) wrote(pointers bool) {
	e.written = true
	e.linked = e.linked || pointers
}

// A resultEffect lists the possible origins of a result word.
type resultEffect struct {
	origin        // storage from before the call
	fresh  bool   // new storage that the caller becomes responsible for
	with   uint64 // new storage that an object behind these results may own
	cyclic bool   // the new storage may lead back to itself
	keeps  origin // older storage that the new storage leads to

	// If unplanned is set, the function has no plan for some of the new
	// storage, so the caller cannot rely on being the only owner.
	unplanned bool
}

// An origin describes storage that existed before a call.
type origin struct {
	inputs  [2]uint64 // storage of these inputs, or reached from there
	unknown bool      // storage that others are responsible for
}

// mixed reports whether the result is new storage in some cases and older
// storage in others. The caller has no way to tell.
func (r *resultEffect) mixed() bool {
	return r.fresh && (r.origin != origin{} || r.with != 0)
}

// Sets of inputs are bit masks. The inputs from lastInput on share a bit.
// The bit unknownInput stands for storage that an earlier call returned.
const (
	lastInput    = 62
	unknownInput = 63
)

func inputBit(input int32) uint64 {
	if input < 0 {
		return 1 << unknownInput
	}
	return 1 << min(input, lastInput)
}

// eachInput calls f for the inputs in a mask, of n in total.
func eachInput(mask uint64, n int, f func(int)) {
	mask &^= 1 << unknownInput
	for ; mask != 0; mask &= mask - 1 {
		i := bits.TrailingZeros64(mask)
		if i == lastInput {
			for ; i < n; i++ {
				f(i)
			}
			return
		}
		f(i)
	}
}

// at returns the effect on an external object.
func (sum *summary) at(info objectInfo) *effect {
	level := 0
	if info.depth > 1 {
		level = 1
	}
	return &sum.inputs[info.input][level]
}

// passes reports whether something may refer to storage behind input i, but not to
// the input, because of the call.
func (sum *summary) passes(i int) bool {
	bit := inputBit(int32(i))
	e := &sum.inputs[i][1]
	return e.causes != 0 || e.into|e.within != 0 || slices.ContainsFunc(sum.results, func(r resultEffect) bool {
		return (r.inputs[1]|r.keeps.inputs[1])&bit != 0
	})
}

// provides reports whether the caller may get pointers from the function: as
// results, or in storage that the inputs lead to.
func (sum *summary) provides() bool {
	return len(sum.results) != 0 ||
		slices.ContainsFunc(sum.inputs, func(in inputEffect) bool { return in[0].linked || in[1].linked })
}

// importedSummary returns a summary of a function in another package that
// has none in its export data. It is based on what escape analysis recorded
// about the parameters, and says nothing about who is responsible for the
// results.
//
// Escape analysis loses track of a pointer that is converted to an integer,
// and abi.NoEscape does that on purpose. So a result that is an
// unsafe.Pointer may be any argument, and one that is a uintptr may be the
// address of any argument, whatever the tags say. An integer inside a
// larger result does not matter, because package unsafe requires that the
// caller converts it back in the expression that has the call.
//
// It also ignores some assignments that do not matter for escaping. See
// mingle.
func importedSummary(fn *ir.Func, l *layouts) *summary {
	sig := fn.Type()
	sum := &summary{opaque: causeImported, meddles: true, recovers: true}
	var ends []int          // of the words of each result
	var words []*types.Type // of all results
	var untyped []int       // result words of type unsafe.Pointer
	var address cause       // causeAddress if there is a uintptr
	var inputs []*types.Type
	for _, f := range sig.Results() {
		for k, t := range l.of(f.Type).words {
			if t.IsUnsafePtr() {
				untyped = append(untyped, len(sum.results)+k)
			}
		}
		words = append(words, l.of(f.Type).words...)
		if f.Type.IsUintptr() {
			address = causeAddress
		}
		sum.unknownResults(l.of(f.Type).len())
		ends = append(ends, len(sum.results))
	}
	for _, p := range sig.RecvParams() {
		params := l.of(p.Type).words
		sum.params = append(sum.params, int32(len(params)))
		inputs = append(inputs, params...)
		leaks := escape.ParseLeaks(p.Note)
		for _, from := range params {
			// The tag counts the pointers from the parameter to what it is
			// about. All storage beyond the first one is at level 1.
			var in inputEffect
			for level := range in {
				// The tag mentions calls of a function value only if
				// their results matter.
				in[level].called = true
				in[level].causes = address
				if h := leaks.Heap(); h >= 0 && min(h, 1) <= level {
					in[level].causes |= causeImported
				}
				// The tag does not say whether the pointers change.
				if m := leaks.Mutator(); m >= 0 && min(m, 1) <= level {
					in[level].wrote(true)
				}
				for _, k := range untyped {
					sum.results[k].inputs[level] |= inputBit(int32(len(sum.inputs)))
				}
			}
			begin := 0
			for i, end := range ends {
				// Results that the tag has no room for count as the heap.
				if i < maxTaggedResults {
					if d := leaks.Result(i); d >= 0 {
						for k := begin; k < end; k++ {
							for level := min(d, 1); level < 2; level++ {
								sum.results[k].inputs[level] |= inputBit(int32(len(sum.inputs)))
							}
							sum.untyped = sum.untyped || mayDisguise(from, words[k], d > 0)
						}
					}
				}
				begin = end
			}
			sum.inputs = append(sum.inputs, in)
		}
	}
	sum.mingle(inputs)
	return sum
}

// mingle adds that the function may copy pointers from anywhere behind its
// inputs, which have the given types, to all storage behind them that it
// writes to. Escape analysis does not say so if a method has p.x = p.y, since
// that changes no lifetime as far as the stack is concerned. The same holds for
// a function such as reflect.Copy, which calls another without a Go body that
// promises to keep nothing.
//
// Nothing says either whether the function looks inside maps.
func (sum *summary) mingle(inputs []*types.Type) {
	leads := func(t *types.Type) bool { return !leadsNowhere(t) }
	sum.inMaps = sum.provides() && slices.ContainsFunc(inputs, leads)
	var into uint64
	for i, in := range sum.inputs {
		if (in[0].linked || in[1].linked) && !leadsNowhere(inputs[i]) {
			into |= inputBit(int32(i))
		}
	}
	for i := range sum.inputs {
		if !leadsNowhere(inputs[i]) {
			sum.inputs[i][1].into |= into
		}
	}
}

// maxTaggedResults is the number of results that escape analysis tags
// can name.
const maxTaggedResults = 5

// disguises reports whether the function may give its caller a pointer that
// does not have the type of the storage.
func (v *solver) disguises() bool {
	if !v.Untyped {
		return false
	}
	for _, r := range v.Results {
		if slices.ContainsFunc(v.types(r), func(t *types.Type) bool { return !leadsNowhere(t) }) {
			return true
		}
	}
	return slices.ContainsFunc(v.effect.inputs, func(in inputEffect) bool { return in[0].linked || in[1].linked })
}

// mayDisguise reports whether an imported function can use package unsafe,
// without that the types show it, to return what a parameter word of type
// from refers to as a word of type to. If deep is set, the result is storage
// found behind that.
func mayDisguise(from, to *types.Type, deep bool) bool {
	if leadsNowhere(to) {
		return false
	}
	have, want := storageType(from), storageType(to)
	return deep || have == nil || want == nil || !canRefer(to, have)
}

// noescapeSummary returns the summary of a function without a Go body
// that promises to keep none of its inputs. The promise says nothing about what
// the inputs lead to, or about parts of it, so that may be in the results.
func noescapeSummary(fn *ir.Func, l *layouts) *summary {
	sum := &summary{opaque: causeNoBody, meddles: true, recovers: true}
	var inputs []*types.Type
	for _, p := range fn.Type().RecvParams() {
		words := l.of(p.Type).words
		sum.unknownParam(int32(len(words)), 0)
		inputs = append(inputs, words...)
	}
	for _, f := range fn.Type().Results() {
		sum.unknownResults(l.of(f.Type).len())
	}
	for k := range sum.results {
		for i := range inputs {
			for level := range sum.results[k].inputs {
				sum.results[k].inputs[level] |= inputBit(int32(i))
			}
			sum.untyped = true
		}
	}
	sum.mingle(inputs)
	return sum
}

// linkedSummary returns the summary of fn, a function without a body, for which
// go:linkname provides that of another function. It returns nil if their operands
// or results do not consist of the same words. The types may be different, as they
// are for reflect.mapaccess, where a map is an unsafe.Pointer. For the caller that
// is a conversion.
func linkedSummary(fn, body *ir.Func, l *layouts) *summary {
	same := func(a, b []*types.Field) bool {
		return slices.EqualFunc(a, b, func(p, q *types.Field) bool {
			return p.Type.IsUintptr() == q.Type.IsUintptr() && l.of(p.Type).len() == l.of(q.Type).len()
		})
	}
	x, y := fn.Type(), body.Type()
	if !same(x.RecvParams(), y.RecvParams()) || !same(x.Results(), y.Results()) {
		return nil
	}
	sum := mustDecode(body, l)
	if types.Identical(x, y) {
		return sum
	}
	sum.untyped = sum.untyped || sum.provides()
	sum.inMaps = sum.untyped // the types of the body need not show that it gets a map
	i := 0
	for _, p := range x.RecvParams() {
		for _, t := range l.of(p.Type).words {
			if t.IsMap() {
				// The body may see it as a pointer. See solver.tables.
				sum.inputs[i][0].add(&sum.inputs[i][1])
				for k := range sum.results {
					r := &sum.results[k]
					r.inputs[0] |= r.inputs[1] & inputBit(int32(i))
					r.keeps.inputs[0] |= r.keeps.inputs[1] & inputBit(int32(i))
				}
			}
			i++
		}
	}
	return sum
}

// anything returns the summary of a function that may do anything with
// its inputs, for reason why. The operands of c follow another parameter
// of lead words, unless lead is negative.
func anything(lead int32, c *Call, why cause) *summary {
	sum := &summary{opaque: why, meddles: true, recovers: true}
	if lead >= 0 {
		sum.unknownParam(lead, why)
	}
	for _, r := range c.Args {
		sum.unknownParam(r.N, why)
	}
	for _, r := range c.Results {
		sum.unknownResults(r.N)
	}
	return sum
}

// unknownParam adds a parameter of n words that the function may write to
// and call. If why is not 0 it may also keep them.
func (sum *summary) unknownParam(n int32, why cause) {
	sum.params = append(sum.params, n)
	e := effect{causes: why, written: true, linked: true, called: true}
	for range n {
		sum.inputs = append(sum.inputs, inputEffect{e, e})
	}
}

func (sum *summary) unknownResults(n int32) {
	for range n {
		sum.results = append(sum.results, resultEffect{origin: origin{unknown: true}})
	}
}

// summarize adds what holds at a return to the summary. For the objects
// in inside, another object may be responsible, whether the results lead to
// that or not.
func (v *solver) summarize(s *state, inside map[object]bool) {
	// The storage each result refers to, and what is reached from there.
	var direct, inner []setID
	for _, r := range v.Results {
		for _, x := range v.read(s, r, r.N) {
			direct = append(direct, x)
			inner = append(inner, v.behind(s, x))
		}
	}
	// ours reports whether o may be storage that a call by this function
	// created, and nobody else knows about it.
	ours := func(o object) bool {
		return (at(s.held, int32(o)) != unset || v.info(o).isMadeByCallee()) && !v.escapes(s, o)
	}
	overlap := func(x, y setID) bool {
		return slices.ContainsFunc(v.list(x), func(a wordAddr) bool {
			o := objectOf(a)
			return ours(o) && v.member(y, o)
		})
	}
	held := func(x setID) bool {
		return slices.ContainsFunc(v.list(x), func(a wordAddr) bool { return inside[objectOf(a)] })
	}
	owned, unowned := empty, empty
	for k := range direct {
		r := &v.effect.results[k]
		if !v.classify(s, direct[k], &r.origin) {
			continue
		}
		v.classify(s, inner[k], &r.keeps)
		alone := true
		if held(direct[k]) {
			r.with |= inputBit(int32(k))
			alone = false
		}
		for j := range direct {
			if j == k {
				continue
			}
			// If two results lead to the same object, the first of those
			// that refer to it directly is responsible.
			if overlap(direct[k], inner[j]) || j < k && (overlap(direct[k], direct[j]) || overlap(inner[k], inner[j])) {
				r.with |= inputBit(int32(j))
				alone = false
			}
		}
		if alone {
			r.fresh = true
			r.cyclic = r.cyclic || overlap(direct[k], inner[k])
			owned = v.union(owned, direct[k])
		} else {
			unowned = v.union(unowned, direct[k])
		}
	}
	// The caller releases what a fresh result refers to. If another
	// result is the only one that refers to it, the caller does not know.
	for _, a := range v.list(unowned) {
		if o := objectOf(a); at(s.held, int32(o)) != unset && !v.escapes(s, o) && !v.member(owned, o) {
			v.unplaced(o, "returned while something else may own it")
		}
	}
}

// withdraw marks the results that may be storage of a site without a plan.
// That can be so because of other paths than the one that returns it.
//
// It does the same with storage that may be a map whose tables are in use without
// it. If a call returned it as a pointer to something else, this function does not
// release the tables. But its caller would do so if it gets a map or an interface.
func (v *solver) withdraw() {
	var words []*types.Type
	for _, r := range v.Results {
		words = append(words, v.types(r)...)
	}
	for id, site := range v.Sites {
		r := v.report(siteID(id))
		if r == nil {
			continue
		}
		disguised := v.Untyped && v.inMaps && site.Kind == siteCall && mayBePart(site.Type) && !site.Type.IsInterface()
		for _, w := range v.facts[id].returned {
			if r.class > classBounded || v.facts[id].opened || disguised && (words[w].IsInterface() || words[w].IsMap()) {
				v.effect.results[w].unplanned = true
			}
		}
	}
}

// classify adds the older storage among addrs to from, and reports whether
// there is storage of this function.
func (v *solver) classify(s *state, addrs setID, from *origin) (local bool) {
	for _, a := range v.list(addrs) {
		o := objectOf(a)
		info := v.info(o)
		switch {
		case info.kind == objFunc:
			// It refers to nothing, but without an origin the caller would
			// take the result for nil, and a call of it for a panic.
			from.unknown = true
		case info.kind == objGlobal || v.member(s.shared, o) && info.input != returnedInput:
			from.unknown = true
		case info.kind == objExternal && info.input < 0:
			from.unknown = true
			if info.input == returnedInput {
				v.effect.opaque |= causeUnowned
			}
		case info.kind == objExternal:
			from.inputs[min(info.depth, 2)-1] |= inputBit(info.input)
		case v.member(s.lent, o):
			// The caller does not find it there by itself, because this
			// function created it.
			from.inputs[1] |= v.lentTo[o]
			from.unknown = true
		default:
			local = true
			// Another object may be responsible for what a call returned.
			if info.isMadeByCallee() || info.site != noSite && v.facts[info.site].mixed {
				from.unknown = true
			}
		}
	}
	return local
}

// behind returns the addresses found in the storage that addrs refer to,
// and in turn in the storage those refer to.
func (v *solver) behind(s *state, addrs setID) setID {
	var found []wordAddr
	opened := make(map[object]bool)
	added := make(map[setID]bool)
	work := slices.Clone(v.list(addrs))
	for len(work) != 0 {
		o := objectOf(work[len(work)-1])
		work = work[:len(work)-1]
		if opened[o] {
			continue
		}
		opened[o] = true
		v.steps++
		info := *v.info(o)
		if info.kind == objGlobal {
			found = append(found, addrOf(o, unknownOffset)) // it stands for everything
			continue
		}
		for k, t := range info.words.words {
			if x := v.word(s, info.base+int32(k), t); !added[x] {
				added[x] = true
				found = append(found, v.list(x)...)
				work = append(work, v.list(x)...)
			}
		}
	}
	return v.of(found...)
}

// A callee is one function that a call may run. For each input it has the
// value and what is reached from there.
type callee struct {
	sum        *summary
	fn         *ir.Func // or nil
	vals, deep []setID
}

// call applies a call. The callee may fail after any of its effects, but
// then there are no results. If it returns, its outline is more precise than
// the effects.
func (v *solver) call(s *state, e *Event, fail func(*state)) {
	c := e.Call
	callees, called := v.callees(s, c)
	if slices.ContainsFunc(callees, func(f *callee) bool { return f.sum.recovers }) {
		v.caught = v.caught || e.Node.Op() == ir.ODEFER
		// The frame of a wrapper does not count for recover.
		v.effect.recovers = v.effect.recovers || v.Fn.Wrapper()
	}
	v.reach(s, callees)
	outlined := v.outlined(s, callees, called)
	if outlined {
		failed, noting := s.copy(), v.noting
		v.noting = v.noting && v.caught
		v.perform(failed, callees, called)
		fail(failed)
		v.noting = noting
		v.reach(s, callees)
	} else {
		v.perform(s, callees, called)
		fail(s)
	}

	vals, owned := v.results(s, c, callees, outlined)
	for i, r := range c.Results {
		v.assign(s, r, vals[:r.N], gone)
		for k, site := range c.Sites[i] {
			if owned[k] {
				set(&s.held, int32(v.young[site]), v.of(v.cells(r).lo+int32(k)))
			}
		}
		vals, owned = vals[r.N:], owned[r.N:]
	}
}

// callees returns the functions that c may run. It also returns the
// addresses of functions whose body is not known.
func (v *solver) callees(s *state, c *Call) (list []*callee, unknown setID) {
	add := func(fn *ir.Func, lead int32, vals []setID) {
		sum, why := v.resolve(fn)
		if sum != nil && !fits(sum, lead, c) {
			sum, why = nil, causeDynamic
		}
		if sum == nil {
			sum = anything(lead, c, why)
		}
		params := sum.params
		if lead >= 0 {
			params = params[1:]
		}
		for i, n := range params {
			vals = append(vals, v.read(s, c.Args[i], n)...)
		}
		list = append(list, &callee{sum: sum, fn: fn, vals: vals})
	}
	unknown = empty
	switch {
	case c.Static != nil:
		add(c.Static, -1, nil)
	case c.Iface:
		add(nil, -1, nil)
	default:
		// A call of a nil function fails.
		for _, a := range v.list(v.read(s, c.Fun, 1)[0]) {
			if fn, lead, vals := v.body(s, a); fn != nil {
				add(fn, lead, vals)
			} else {
				unknown = v.union(unknown, v.of(a))
			}
		}
		if unknown != empty {
			add(nil, -1, nil)
		}
	}
	return list, unknown
}

// body returns the function that a function value runs, or nil if that is
// not known. If lead is not negative, the function has a first parameter
// of lead words that the caller does not provide: the closure itself, or
// the receiver of a method value.
func (v *solver) body(s *state, a wordAddr) (fn *ir.Func, lead int32, vals []setID) {
	info := *v.info(objectOf(a))
	switch {
	case info.fn == nil:
		return nil, -1, nil
	case info.kind == objFunc:
		return info.fn, -1, nil
	case !info.bound:
		return info.fn, 1, []setID{v.of(a)}
	}
	for k, t := range info.words.words {
		vals = append(vals, v.word(s, info.base+int32(k), t))
	}
	return info.fn, info.words.len(), vals
}

// fits reports whether the operands of a call match a summary. They may
// not if the callee is found by following a function value whose type
// was converted.
func fits(sum *summary, lead int32, c *Call) bool {
	params, results := sum.params, int32(0)
	if lead >= 0 {
		if len(params) == 0 || params[0] != lead {
			return false
		}
		params = params[1:]
	}
	for _, r := range c.Results {
		results += r.N
	}
	return len(params) == len(c.Args) && len(sum.results) == int(results)
}

// perform applies the effects of a call that runs one of callees, and
// possibly the functions called.
//
// The callee may in turn call functions that its inputs lead to, in any
// order and any number of times, before or after its own effects. So the
// effects are repeated until they add nothing. The same is done in an untyped
// function, where the callee may find through one operand what it has stored
// through another, although by their types the two are different storage.
func (v *solver) perform(s *state, callees []*callee, called setID) {
	round := func() {
		v.reach(s, callees)
		for _, f := range callees {
			called = v.union(called, v.apply(s, f))
		}
		var unknown []int32
		for _, a := range v.list(called) {
			if info := v.info(objectOf(a)); info.isMade() && info.fn == nil {
				unknown = append(unknown, a)
			} else {
				called = v.union(called, v.invoke(s, a))
			}
		}
		if len(unknown) != 0 {
			// They may do anything to what they capture.
			v.share(s, v.behind(s, v.of(unknown...)), causeDynamic)
			v.effect.meddles = true
			v.meddle(s)
		}
	}
	round()
	for called != empty || v.Untyped {
		before, was := s.copy(), called
		round()
		if called == was && s.equal(before) {
			break
		}
	}
}

// reach finds what the inputs of callees lead to in state s.
func (v *solver) reach(s *state, callees []*callee) {
	for _, f := range callees {
		f.deep = make([]setID, len(f.vals))
		for i, x := range f.vals {
			f.deep[i] = v.behind(s, x)
			if i < len(f.sum.inputs) && f.sum.passes(i) {
				v.lookInside(f.deep[i])
			}
		}
		if f.fn == nil {
			continue // nothing is known about any storage
		}
		var words []*types.Type
		for _, p := range f.fn.Type().RecvParams() {
			words = append(words, v.layouts.of(p.Type).words...)
		}
		lead := len(f.sum.inputs) - len(words) // 1 for a closure
		for k, t := range words {
			if i := lead + k; 0 <= i && i < len(f.vals) && f.sum.passes(i) {
				f.deep[i] = v.union(f.deep[i], v.tables(f.vals[i], t))
			}
		}
	}
}

// invoke accounts for calls of the function at a with operands that are
// not known. The functions that these operands lead to need no attention
// here, because the operands are known where they are provided, and count
// as shared there. It returns functions that may be called in turn.
func (v *solver) invoke(s *state, a wordAddr) (called setID) {
	info := *v.info(objectOf(a))
	switch info.kind {
	case objFunc:
		return empty // it has no other inputs
	case objGlobal:
		v.effect.meddles = true
		v.meddle(s)
		return empty
	case objExternal:
		// The caller may know the function, and then what it does.
		if info.input >= 0 {
			v.effect.at(info).called = true
		} else {
			v.effect.meddles = true
		}
		v.meddle(s)
		return empty
	}
	fn, _, vals := v.body(s, a)
	sum, why := v.resolve(fn)
	if sum == nil {
		v.share(s, v.merge(vals), why)
		v.effect.meddles = true
		v.meddle(s)
		return empty
	}
	f := &callee{sum: sum, fn: fn, vals: vals}
	v.reach(s, []*callee{f})
	others := v.union(v.unknown(), v.union(s.shared, s.lent))
	for len(f.vals) < len(sum.inputs) {
		f.vals = append(f.vals, others)
		f.deep = append(f.deep, others)
	}
	called = v.apply(s, f)
	// It is not known here what happens to the results.
	for _, r := range sum.results {
		v.share(s, v.union(v.from(f, r.origin), v.from(f, r.keeps)), causeDynamic)
	}
	return called
}

// from returns the storage of the inputs of f that an origin names.
func (v *solver) from(f *callee, o origin) setID {
	all := empty
	for level, from := range [2][]setID{f.vals, f.deep} {
		if o.inputs[level]>>unknownInput != 0 {
			all = v.union(all, v.unknown())
		}
		eachInput(o.inputs[level], len(from), func(i int) { all = v.union(all, v.anywhere(from[i])) })
	}
	return all
}

// results returns the possible values of the result words of a call, and
// which of them the caller becomes responsible for. It creates the new
// storage, but leaves it to the caller to name an owner. If outlined is
// set, it also applies the outlines of the callees.
func (v *solver) results(s *state, c *Call, callees []*callee, outlined bool) (vals []setID, owned []bool) {
	var words []*types.Type
	for _, r := range c.Results {
		words = append(words, v.types(r)...)
	}
	sites := slices.Concat(c.Sites...)
	owned = make([]bool, len(sites))
	for w, site := range sites {
		// The same result may be new storage from one callee and older
		// storage from another.
		var all resultEffect
		for _, f := range callees {
			r := &f.sum.results[w]
			all.fresh = all.fresh || r.fresh
			all.with |= r.with
			all.unplanned = all.unplanned || r.unplanned
			if r.origin != (origin{}) {
				all.unknown = true
			}
		}
		facts := &v.facts[site]
		if !all.fresh {
			facts.joint = facts.joint || all.with != 0
			continue
		}
		owned[w] = !all.mixed() && !all.unplanned
		facts.mixed = facts.mixed || all.mixed()
		facts.joint = facts.joint || all.unplanned
		// The operands may include the result of an earlier call.
		var operands [][]setID
		for _, f := range callees {
			operands = append(operands, f.vals, f.deep)
		}
		set(&s.held, int32(v.create(s, site, operands...)), v.of(notHeld))
	}

	vals = slices.Repeat([]setID{empty}, len(sites))
	for _, f := range callees {
		if outlined {
			b := v.settle(s, c, f, len(callees))
			for w, list := range b.out.results {
				if f.sum.results[w].unknown {
					v.facts[sites[w]].opaque |= f.sum.opaque
				}
				vals[w] = v.union(vals[w], b.values(list, words[w]))
			}
			continue
		}
		// If results share storage, one object stands for whatever any
		// of them refers to, the other results included.
		common := empty
		if slices.ContainsFunc(f.sum.results, func(r resultEffect) bool { return r.with != 0 }) {
			common = v.of(addrOf(v.inside(sites[0]), unknownOffset))
			for w, site := range sites {
				if f.sum.results[w].fresh {
					common = v.union(common, v.of(addrOf(v.young[site], unknownOffset)))
				}
			}
			v.fill(s, v.inside(sites[0]), common)
		}
		for w, r := range f.sum.results {
			site := sites[w]
			x := v.from(f, r.origin)
			if r.unknown {
				x = v.union(x, v.union(v.unknown(), v.escaped(s, words[w])))
				if f.sum.opaque != 0 {
					v.facts[site].opaque |= f.sum.opaque
					x = v.union(x, v.of(addrOf(v.deepest(returnedInput), unknownOffset)))
				}
			}
			kept := v.from(f, r.keeps)
			others := empty
			if r.keeps.unknown {
				others = v.union(v.unknown(), v.union(s.shared, s.lent))
			}
			if r.with != 0 {
				x = v.union(x, common)
				v.retain(s, kept, v.inside(sites[0]))
				v.fill(s, v.inside(sites[0]), v.union(kept, others))
			}
			if r.fresh {
				o := v.young[site]
				x = v.union(x, v.of(addrOf(o, 0)))
				inner := common
				if inner == empty {
					inner = v.of(addrOf(v.inside(site), unknownOffset))
				}
				if r.cyclic {
					inner = v.union(inner, v.of(addrOf(o, unknownOffset)))
				}
				v.retain(s, kept, o)
				inner = v.union(inner, v.union(kept, others))
				v.fill(s, o, inner)
				v.fill(s, v.inside(site), inner)
			}
			vals[w] = v.union(vals[w], x)
		}
	}
	return vals, owned
}

// fill adds addrs to the contents of all words of o.
func (v *solver) fill(s *state, o object, addrs setID) {
	info := *v.info(o)
	for c := info.base; c < info.base+info.words.len(); c++ {
		set(&s.cells, c, v.union(v.get(s, c), addrs))
	}
}

// apply performs the effects of a function on storage that its inputs
// lead to. It returns the function values among that storage that the
// function may call.
func (v *solver) apply(s *state, f *callee) (called setID) {
	v.Untyped = v.Untyped || f.sum.untyped
	v.inMaps = v.inMaps || f.sum.inMaps
	if f.sum.meddles {
		v.effect.meddles = true
		v.meddle(s)
	}
	called = empty
	for i := range f.sum.inputs {
		for level, x := range [2]setID{f.vals[i], f.deep[i]} {
			in := &f.sum.inputs[i][level]
			if in.written {
				v.exclusive(s, noSlot, x)
				for j := range f.vals {
					if j != i {
						v.overlap(s, x, v.union(f.vals[j], f.deep[j]))
					}
				}
				v.scribble(s, x, in.linked)
			}
			if in.causes != 0 {
				v.share(s, x, in.causes)
			}
			if in.called {
				called = v.union(called, v.functions(x))
			}
			if in.into>>unknownInput != 0 {
				v.share(s, x, causeStored)
			}
			eachInput(in.into, len(f.vals), func(j int) {
				v.keep(s, x, v.union(f.vals[j], f.deep[j]))
			})
			// There is no object here for one that the callee created, so
			// x cannot be found through its container. Count x as lent.
			var holders uint64
			eachInput(in.within, len(f.vals), func(j int) {
				for _, a := range v.list(v.union(f.vals[j], f.deep[j])) {
					switch info := v.info(objectOf(a)); info.kind {
					case objGlobal, objFunc:
					case objExternal:
						holders |= inputBit(info.input)
					default:
						holders |= 1 << unknownInput
					}
				}
			})
			if holders != 0 {
				v.lend(s, x, holders, true)
				for _, a := range v.list(x) {
					grow(&v.hidden, int(objectOf(a)))
					v.hidden[objectOf(a)] = true
				}
			}
		}
	}
	// The effects have no order. The callee may have made the storage of an
	// input available to others before it stored something there.
	for i := range f.sum.inputs {
		for level, x := range [2]setID{f.vals[i], f.deep[i]} {
			if f.sum.inputs[i][level].linked {
				v.noteStoresIn(s, x)
			}
		}
	}
	return called
}

// functions returns the addresses in addrs that may be function values
// with captured variables.
func (v *solver) functions(addrs setID) setID {
	var list []int32
	for _, a := range v.list(addrs) {
		if info := v.info(objectOf(a)); info.kind != objFunc && (info.typ == nil || info.typ.Kind() == types.TFUNC) {
			list = append(list, a)
		}
	}
	return v.of(list...)
}

// scribble accounts for a callee writing to the storage at addrs.
func (v *solver) scribble(s *state, addrs setID, linked bool) {
	seen := make(map[object]bool)
	for _, a := range v.list(addrs) {
		o := objectOf(a)
		if seen[o] {
			continue
		}
		seen[o] = true
		info := *v.info(o)
		switch info.kind {
		case objFunc:
			continue
		case objGlobal:
			if linked {
				v.effect.meddles = true
				v.meddle(s)
			}
			continue
		case objExternal:
			if info.input >= 0 {
				v.effect.at(info).wrote(linked)
			} else if linked {
				v.effect.meddles = true
			}
			if linked {
				v.meddle(s)
			}
			if info.input < 0 {
				continue
			}
		}
		if !linked {
			continue
		}
		for k, t := range info.words.words {
			// The callee cannot tell whether what it overwrites had its
			// owner here, so it cannot release that.
			c := info.base + int32(k)
			if v.isVariable(o) {
				for _, b := range v.list(v.get(s, c)) {
					if p := objectOf(b); v.holds(s, c, p) {
						v.unplaced(p, "a callee may overwrite its owner")
					}
				}
			}
			set(&s.cells, c, v.union(v.get(s, c), v.union(v.unknown(), v.escaped(s, t))))
		}
	}
}

// keep accounts for a callee storing addrs somewhere in the storage at
// into. The caller remains responsible if that is a variable. Otherwise
// the object that refers to the storage from now on is.
func (v *solver) keep(s *state, addrs, into setID) {
	v.publish(s, into, addrs)
	seen := make(map[object]bool)
	for _, b := range v.list(into) {
		t := objectOf(b)
		if seen[t] {
			continue
		}
		seen[t] = true
		info := *v.info(t)
		if info.kind == objGlobal || info.kind == objFunc {
			continue
		}
		v.fill(s, t, addrs)
		if info.kind == objExternal || v.isVariable(t) {
			continue
		}
		v.retain(s, addrs, t)
	}
}

// retain makes container responsible for the storage at addrs.
func (v *solver) retain(s *state, addrs setID, container object) {
	for _, a := range v.list(addrs) {
		o := objectOf(a)
		if o == container && v.single(o) || at(s.held, int32(o)) == unset || v.holds(s, heldFrame, o) {
			continue
		}
		v.contain(o, container)
		set(&s.held, int32(o), v.of(heldHeap))
	}
}

// anywhere returns the addresses of all words of the objects in addrs.
func (v *solver) anywhere(addrs setID) setID {
	list := slices.Clone(v.list(addrs))
	for i, a := range list {
		list[i] = addrOf(objectOf(a), unknownOffset)
	}
	return v.of(list...)
}
