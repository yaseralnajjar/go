// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A watcher compares the outlines of functions with what the interpreter
// does. At each call it notes which objects others can reach, that is,
// package-level variables and goroutines. When the call returns, the
// outline must account for
//
//   - what the words of all objects hold that the caller can reach,
//   - the objects that others can reach because of the call, and
//   - the words that were stored after that.
//
// It uses only the memory of the interpreter and the outline.
type watcher struct {
	outlines map[*ir.Func]*outline
	stack    []*watched
	errs     []string
	stats    outlineStats

	// after is called at the end of each call, or nil. See TestContract.
	after func(in *interpreter, c *watched, results [][]pointer, panicked bool)
}

// outlineStats counts what the calls gave the watcher to check.
type outlineStats struct {
	calls, skipped, made, changed, published, late int
}

// A watched is a call that has not returned yet.
type watched struct {
	fn     *ir.Func
	out    *outline
	inputs [][]pointer             // by input word; the elements of an array share one
	before map[*memory][][]pointer // contents of all storage that existed
	public map[*memory]bool        // what others could reach
	reach  []map[*memory]bool      // by input word, except directly
	stores map[lateStore]bool
	opaque bool // a function that the caller provided was called
}

// A lateStore is a word of an object that others could already reach
// because of the call when something was stored there.
type lateStore struct {
	mem  *memory
	word int32
}

// contents returns the values of each word of m, as the layout of the
// analysis has them.
func (m *memory) contents() [][]pointer {
	switch m.kind {
	case memMap, memChan:
		var words [][]pointer
		for _, e := range m.entries {
			if e == nil {
				continue
			}
			for k, vals := range e.contents() {
				if k == len(words) {
					words = append(words, nil)
				}
				words[k] = append(words[k], vals...)
			}
		}
		return words
	case memClosure:
		var words [][]pointer
		if m.bound {
			words = wordsOf(m.fn.Type().Recv().Type, m.receiver)
		}
		if m.fn == nil || m.env == nil {
			return words
		}
		for _, cv := range m.fn.ClosureVars {
			if v := m.env[cv]; !cv.Byval() {
				words = append(words, []pointer{{mem: v}})
			} else {
				words = append(words, v.contents()...)
			}
		}
		return words
	}
	words := make([][]pointer, len(m.shape))
	for k, d := range m.shape {
		lo := m.start(int32(k))
		words[k] = slices.Clone(m.words[lo : lo+d*m.count])
	}
	return words
}

// wordsOf splits a value of type t into its words.
func wordsOf(t *types.Type, vals []pointer) [][]pointer {
	var words [][]pointer
	for _, n := range shapeOf(t) {
		words = append(words, vals[:n:n])
		vals = vals[n:]
	}
	return words
}

// reachable adds the storage that vals lead to.
func reachable(found map[*memory]bool, vals ...pointer) {
	for _, x := range vals {
		if x.mem == nil || x.mem.static() || found[x.mem] {
			continue
		}
		found[x.mem] = true
		for _, word := range x.mem.contents() {
			reachable(found, word...)
		}
	}
}

// public returns the storage that others can reach.
func (in *interpreter) public() map[*memory]bool {
	found := make(map[*memory]bool)
	reachable(found, pointer{mem: in.globals})
	reachable(found, in.spawned...)
	return found
}

// enter notes the state at the begin of a call. If the call can recover a panic,
// thrown is the value of that. Whoever panics gives up what the value leads to,
// so it counts as public.
func (w *watcher) enter(in *interpreter, fn *ir.Func, closure *memory, args [][]pointer, thrown pointer) *watched {
	c := &watched{
		fn: fn, out: w.outlines[fn], public: in.public(),
		before: make(map[*memory][][]pointer), stores: make(map[lateStore]bool),
	}
	reachable(c.public, thrown)
	if closure != nil && len(fn.ClosureVars) != 0 {
		c.inputs = append(c.inputs, []pointer{{mem: closure}})
	}
	if closure != nil && closure.bound {
		args = append([][]pointer{closure.receiver}, args...)
	}
	for i, p := range fn.Type().RecvParams() {
		c.inputs = append(c.inputs, wordsOf(p.Type, args[i])...)
	}
	for _, vals := range c.inputs {
		reach := make(map[*memory]bool)
		for _, x := range vals {
			if x.mem != nil {
				reachable(reach, slices.Concat(x.mem.contents()...)...)
			}
		}
		c.reach = append(c.reach, reach)
	}
	known := make(map[*memory]bool)
	reachable(known, slices.Concat(c.inputs...)...)
	for m := range c.public {
		known[m] = true
	}
	for m := range known {
		c.before[m] = m.contents()
	}
	// What a closure from outside does with its variables is not the
	// callee's responsibility. The summary says that it may be called.
	for _, outer := range w.stack {
		if closure != nil && outer.before[closure] != nil {
			outer.opaque = true
		}
	}
	w.stack = append(w.stack, c)
	return c
}

// store records a store that is about to happen, unless the outline does not
// have to say which object it changes. See storeTimes.
func (w *watcher) store(in *interpreter, p pointer, n int32) {
	if p.mem.kind != memHeap && p.mem.kind != memVariable || p.found {
		return
	}
	var public map[*memory]bool
	for _, c := range w.stack {
		if c.out == nil || c.public[p.mem] {
			continue
		}
		if public == nil {
			public = in.public()
		}
		if public[p.mem] {
			for k := range n {
				c.stores[lateStore{p.mem, p.off + k}] = true
			}
		}
	}
}

func (w *watcher) leave(in *interpreter, c *watched, results [][]pointer, panicked bool) {
	w.stack = w.stack[:len(w.stack)-1]
	if w.after != nil {
		w.after(in, c, results, panicked)
	}
	if panicked || c.out == nil || c.opaque {
		w.stats.skipped++
		return
	}
	w.stats.calls++
	m := &matching{watched: c, public: in.public(), failed: make(map[match]bool)}
	for {
		m.used, m.listed, m.known = make(map[match]bool), make(map[finding]bool), make(map[*memory]bool)
		m.again, m.problem = false, ""
		m.check(slices.Concat(results...))
		if !m.again {
			break
		}
	}
	m.checkHidden(slices.Concat(results...))
	w.stats.made += len(m.used)
	w.stats.changed += m.changed
	if m.problem == "" {
		m.checkPublic(slices.Concat(results...), &w.stats)
	}
	if m.problem != "" {
		w.errs = append(w.errs, fmt.Sprintf("outline of %v: %s", c.fn, m.problem))
	}
}

// A matching relates objects of an outline to the memory after the call.
type matching struct {
	*watched
	public  map[*memory]bool
	used    map[match]bool   // new storage that the outline describes
	failed  map[match]bool   // pairs that turned out not to agree
	listed  map[finding]bool // false where the outline has only unknown storage
	known   map[*memory]bool // found where the outline has no unknown storage
	again   bool
	changed int
	problem string
}

// A finding is a value found in a word of storage, or among the results if
// mem is nil.
type finding struct {
	mem   *memory
	word  int
	value *memory
}

// A match says that object n of the outline stands for mem. The first word
// of the object is word base of mem, or it is not known which if base is
// negative.
type match struct {
	n    object
	mem  *memory
	base int32
}

// covers reports whether a may be the address x.
func (m *matching) covers(a wordAddr, x pointer) bool {
	o := objectOf(a)
	d := &m.out.objects[o]
	pair := match{o, x.mem, -1}
	if off := offsetOf(a); off != unknownOffset {
		pair.base = x.off - off
		if pair.base < 0 && d.isMade() {
			return false
		}
	}
	switch {
	case d.kind == objFunc:
		return false // see coversAny
	case d.isUnknown():
		return m.watched.public[x.mem] || m.public[x.mem]
	case d.kind == objExternal:
		return m.existing(o, x.mem) && (d.depth > 1 || pair.base < 0 || slices.ContainsFunc(m.inputs[d.input], func(y pointer) bool {
			return y.mem == x.mem && y.off == pair.base
		}))
	}
	if m.before[x.mem] != nil || m.failed[pair] {
		return false
	}
	if m.used[pair] {
		return true // being compared, or compared already
	}
	if !d.creates(x.mem) || d.node == nil && x.mem.creator == m.watched {
		return false // without a node, d describes the result of a call
	}
	m.used[pair] = true
	if !m.agree(pair, x.mem.contents()) {
		m.failed[pair], m.again = true, true
		return false
	}
	return true
}

// creates reports whether the node of d may have created m.
func (d *outlined) creates(m *memory) bool {
	_, variable := d.node.(*ir.Name)
	if variable != (m.kind == memVariable) && d.node != nil {
		return false
	}
	return m.from == nil || d.node == nil || variable || m.from == d.node || m.typ != nil
}

// existing reports whether object o, which describes storage from before
// the call, may stand for mem.
func (m *matching) existing(o object, mem *memory) bool {
	d := &m.out.objects[o]
	if d.depth > 1 {
		return m.reach[d.input][mem]
	}
	return slices.ContainsFunc(m.inputs[d.input], func(x pointer) bool {
		return x.mem == mem && (d.typ == nil || x.typ == nil || x.typ.IsPtr() && types.Identical(x.typ.Elem(), d.typ))
	})
}

// given reports whether input i refers to mem.
func (c *watched) given(i int32, mem *memory) bool {
	return slices.ContainsFunc(c.inputs[i], func(x pointer) bool { return x.mem == mem })
}

// accounts reports whether the outline has x among the values of a word, or
// at least something unknown. That is so for all words of shared objects. The
// word was found at f.
func (m *matching) accounts(vals []wordAddr, shared bool, f finding, x pointer) bool {
	unknown := slices.ContainsFunc(vals, func(a wordAddr) bool { return m.out.objects[objectOf(a)].isUnknown() })
	if m.coversAny(vals, x) {
		m.listed[f] = true
		if !unknown && !shared {
			m.known[x.mem] = true
		}
		return true
	}
	if shared || unknown {
		if !m.listed[f] {
			m.listed[f] = false // see checkHidden
		}
		return true
	}
	return false
}

// checkHidden checks that the outline has shared what a word leads to whose
// contents it does not list. Otherwise the caller would take an object for
// its own that others have.
func (m *matching) checkHidden(results []pointer) {
	hidden := make(map[*memory]bool)
	found := make(map[*memory]bool)
	for f, listed := range m.listed {
		if !listed {
			hidden[f.value] = true
			reachable(found, pointer{mem: f.value})
		}
	}
	if len(hidden) == 0 {
		return
	}
	all := maps.Clone(found)
	reachable(all, results...)
	reachable(all, slices.Concat(m.inputs...)...)

	marked := make(map[*memory]bool)
	for mem := range all {
		for o := range m.out.objects {
			d := &m.out.objects[o]
			switch {
			case d.kind == objFunc || d.isUnknown():
			case d.kind == objExternal:
				marked[mem] = marked[mem] || d.shared != 0 && (m.given(d.input, mem) || m.reach[d.input][mem])
			case m.stands(object(o), mem):
				marked[mem] = marked[mem] || d.shared != 0
			}
		}
	}

	// The caller also shares what shared objects lead to, but it does not see
	// that from words that the outline does not list.
	shared := make(map[*memory]bool)
	var share func(mem *memory)
	share = func(mem *memory) {
		if mem == nil || mem.static() || shared[mem] || hidden[mem] && !marked[mem] {
			return
		}
		shared[mem] = true
		for _, x := range slices.Concat(mem.contents()...) {
			share(x.mem)
		}
	}
	for mem, ok := range marked {
		if ok {
			share(mem)
		}
	}
	for mem := range found {
		// Of storage from before the call, the caller knows what it leads to.
		// New storage could be the unknown storage in a list that has both.
		if !m.watched.public[mem] && (m.before[mem] != nil || m.known[mem]) && !shared[mem] {
			m.fail("others may refer to %s", m.describe(mem))
		}
	}
}

// stands reports whether object o of the outline describes mem.
func (m *matching) stands(o object, mem *memory) bool {
	if m.out.objects[o].kind == objExternal {
		return m.existing(o, mem)
	}
	for base := int32(-1); base < maxWords; base++ {
		if m.used[match{o, mem, base}] {
			return true
		}
	}
	return false
}

// coversAny reports whether one of the addresses in list may be x. It tries
// all, as two objects can stand for storage from the same place, and only one
// of them for storage from an earlier iteration of a loop.
func (m *matching) coversAny(list []wordAddr, x pointer) bool {
	if x.mem == nil || x.mem.static() {
		return true
	}
	found := false
	for _, a := range list {
		if !found || m.out.objects[objectOf(a)].isMade() {
			found = m.covers(a, x) || found
		}
	}
	return found
}

// agree reports whether the object of p accounts for the given contents.
func (m *matching) agree(p match, contents [][]pointer) bool {
	d := &m.out.objects[p.n]
	for w, vals := range contents {
		for _, x := range vals {
			var list []wordAddr
			for k, cell := range d.cells {
				if d.words.mixed || p.base < 0 || p.base+int32(k) == int32(w) {
					list = append(list, cell...)
				}
			}
			outside := !d.words.mixed && p.base >= 0 && (int32(w) < p.base || int32(w) >= p.base+d.words.len())
			if !outside && x.mem != nil && !x.mem.static() && !m.accounts(list, d.shared != 0, finding{p.mem, w, x.mem}, x) {
				return false
			}
		}
	}
	return true
}

func (m *matching) fail(format string, args ...any) {
	if m.problem == "" {
		m.problem = fmt.Sprintf(format, args...)
	}
}

// describe names mem for messages.
func (m *matching) describe(mem *memory) string {
	s := fmt.Sprintf("object %d", mem.id)
	if mem.from != nil {
		s += " from " + line(mem.from)
	}
	for i := range m.inputs {
		if m.given(int32(i), mem) {
			s += fmt.Sprintf(" (input %d)", i)
		} else if m.reach[i][mem] {
			s += fmt.Sprintf(" (behind input %d)", i)
		}
	}
	return s
}

// check compares the results, and what the inputs lead to.
func (m *matching) check(results []pointer) {
	m.changed = 0
	i := 0
	for _, r := range m.fn.Type().Results() {
		for _, d := range shapeOf(r.Type) {
			for range d {
				if x := results[0]; !m.accounts(m.out.results[i], false, finding{nil, i, x.mem}, x) {
					m.fail("result word %d is %s", i, m.describe(x.mem))
				}
				results = results[1:]
			}
			i++
		}
	}
	for mem, old := range m.before {
		if m.watched.public[mem] || m.public[mem] {
			continue // anyone may have changed it
		}
		for w, vals := range mem.contents() {
			for j, x := range vals {
				if x.mem == nil || x.mem.static() || w < len(old) && slices.ContainsFunc(old[w], func(y pointer) bool { return y.mem == x.mem }) && (mem.kind != memHeap || old[w][j].mem == x.mem) {
					continue
				}
				m.changed++
				var list []wordAddr
				shared := false
				for o := range m.out.objects {
					d := &m.out.objects[o]
					if d.kind != objExternal || d.isUnknown() || !m.existing(object(o), mem) {
						continue
					}
					for k, cell := range d.cells {
						if d.words.mixed || d.depth > 1 || slices.ContainsFunc(m.inputs[d.input], func(y pointer) bool {
							return y.mem == mem && y.off+int32(k) == int32(w)
						}) {
							list = append(list, cell...)
							shared = shared || d.shared != 0
						}
					}
				}
				if !m.accounts(list, shared, finding{mem, w, x.mem}, x) {
					m.fail("word %d of %s is now %s", w, m.describe(mem), m.describe(x.mem))
				}
			}
		}
	}
}

// checkPublic compares which objects others can reach, and when they were
// changed.
func (m *matching) checkPublic(results []pointer, stats *outlineStats) {
	// What an operand or a shared object leads to is public if that is. The
	// caller sees this by itself, except where the way there goes through
	// other public storage, such as a package-level variable.
	expected := make(map[*memory]bool)
	var add func(mem *memory)
	add = func(mem *memory) {
		if mem == nil || mem.static() || expected[mem] || m.watched.public[mem] && !m.leads(mem) {
			return
		}
		expected[mem] = true
		for _, x := range slices.Concat(mem.contents()...) {
			add(x.mem)
		}
	}
	for mem := range m.watched.public {
		add(mem)
	}
	visible := make(map[*memory]bool)
	reachable(visible, results...)
	reachable(visible, slices.Concat(m.inputs...)...)
	each := func(mem *memory, f func(d *outlined)) {
		for o := range m.out.objects {
			if d := &m.out.objects[o]; d.kind != objFunc && !d.isUnknown() && m.stands(object(o), mem) {
				f(d)
			}
		}
	}
	for mem := range visible {
		each(mem, func(d *outlined) {
			if d.shared != 0 {
				add(mem)
			}
		})
	}
	for mem := range visible {
		if m.before[mem] == nil && !m.known[mem] {
			continue // to the caller it may be unknown storage, see checkHidden
		}
		if m.public[mem] && !m.watched.public[mem] {
			stats.published++
			if !expected[mem] {
				m.fail("others can reach %s", m.describe(mem))
			}
		}
	}
	for s := range m.stores {
		if !visible[s.mem] || m.before[s.mem] == nil && !m.known[s.mem] {
			continue
		}
		found, ok := false, false
		each(s.mem, func(d *outlined) {
			found = true
			bits := d.stores.shared | d.stores.lent
			ok = ok || bits>>s.word&1 != 0 || bits != 0 && (d.words.mixed || d.depth > 1 || m.interior(s.mem))
			ok = ok || d.kind == objExternal && m.leadsTo(d, s.mem)
		})
		if !found {
			continue // the caller has no way to it but through public storage
		}
		stats.late++
		if !ok {
			m.fail("a store to word %d of %s comes after others can reach it", s.word, m.describe(s.mem))
		}
	}
}

// leads reports whether an input led to mem before the call.
func (m *matching) leads(mem *memory) bool {
	for i := range m.inputs {
		if m.given(int32(i), mem) || m.reach[i][mem] {
			return true
		}
	}
	return false
}

// leadsTo reports whether mem can be reached from storage that existed before
// the call and that the function made available, other than as d. The caller
// can tell, and then does not rely on the order of what the callee did.
func (m *matching) leadsTo(d *outlined, mem *memory) bool {
	for o, ok := range m.out.available() {
		e := &m.out.objects[o]
		if !ok || e == d || e.kind != objExternal || e.isUnknown() {
			continue
		}
		if m.reach[e.input][mem] || e.depth == 1 && m.given(e.input, mem) {
			return true
		}
		now := make(map[*memory]bool)
		if reachable(now, m.inputs[e.input]...); now[mem] {
			return true
		}
	}
	return false
}

// interior reports whether an input refers to the inside of mem, so that
// the outline numbers the words in another way.
func (m *matching) interior(mem *memory) bool {
	return slices.ContainsFunc(slices.Concat(m.inputs...), func(x pointer) bool { return x.mem == mem && x.off != 0 })
}

// watch runs the interpreter as interpret does, and returns what the
// outlines miss.
func watch(fn *ir.Func, seed int64, w *watcher) {
	defer func() {
		w.stack = nil
		if e := recover(); e != nil {
			if _, ok := e.(abandoned); !ok {
				panic(e)
			}
		}
	}()
	in := &interpreter{world: newWorld(), rand: rand.New(rand.NewSource(seed)), watch: w}
	in.call(fn, nil, in.arguments(rand.New(rand.NewSource(seed)), paramTypes(fn)), nil)
}

func outlinesOf(plans map[*ir.Func]*solver) map[*ir.Func]*outline {
	outlines := make(map[*ir.Func]*outline)
	for fn, v := range plans {
		outlines[fn] = v.effect.out
	}
	return outlines
}

// eachWatch watches the runs of all random functions. It calls f with the
// first problem of each function that has one.
func eachWatch(fns []*ir.Func, outlines map[*ir.Func]*outline, stats *outlineStats, f func(fn *ir.Func, seed int64, problem string)) {
	for _, fn := range randomFunctions(fns) {
		for i := range int64(runsPerFunc) {
			w := &watcher{outlines: outlines, stats: *stats}
			watch(fn, i, w)
			*stats = w.stats
			if len(w.errs) != 0 {
				f(fn, i, w.errs[0])
				break
			}
		}
	}
}

// TestOutlines checks that the outline of each function covers what the
// function does.
func TestOutlines(t *testing.T) {
	fns := load(t)
	var stats outlineStats
	bad := 0
	eachWatch(fns, outlinesOf(plansOf(t, analyze(fns))), &stats, func(fn *ir.Func, seed int64, problem string) {
		if bad++; bad <= 4 {
			t.Errorf("%v, seed %d: %s\n%s", fn, seed, problem, source(fn))
		}
	})
	if bad != 0 {
		t.Errorf("%d functions fail", bad)
	}
	t.Logf("%+v", stats)
	if *randomFuncs >= 400 && (stats.calls == 0 || stats.made == 0 || stats.changed == 0 || stats.published == 0 || stats.late == 0) {
		t.Error("the runs leave a part of the outlines unused")
	}
}
