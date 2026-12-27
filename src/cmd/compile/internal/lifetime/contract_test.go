// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"fmt"
	"maps"
	"slices"
	"testing"

	"cmd/compile/internal/ir"
)

// A happening is what a call has done, as far as a summary has to tell. The
// summary itself has no part in it.
type happening struct {
	*watched
	results [][]pointer // by word; none if the function panicked
	olds    []oldStorage
	public  map[*memory]bool // what others can reach now
	open    uint64           // the inputs that lead to public storage now
	after   map[*memory]bool // what all inputs lead to now
}

// An oldStorage is storage from before the call that the call changed or
// published.
type oldStorage struct {
	mem       *memory
	published bool
	through   [2]uint64 // if published, the inputs through which that can have happened
	changed   bool      // it has other pointers
	direct    []*memory // older storage that it refers to now, but did not
	within    []*memory // older storage that new storage in it refers to
}

// existed reports whether mem is storage from before the call. An empty map or
// channel has no contents.
func (c *watched) existed(mem *memory) bool {
	_, ok := c.before[mem]
	return ok
}

// from returns the inputs that referred to mem before the call, and those that
// led to it.
func (c *watched) from(mem *memory) (from [2]uint64) {
	for i := range c.inputs {
		if c.given(int32(i), mem) {
			from[0] |= inputBit(int32(i))
		}
		if c.reach[i][mem] {
			from[1] |= inputBit(int32(i))
		}
	}
	return from
}

// older returns the storage from before the call that vals refer to, themselves
// or through new storage, and plain functions.
func (c *watched) older(vals []pointer, seen map[*memory]bool) (list []*memory) {
	for _, x := range vals {
		switch {
		case x.mem == nil || x.mem.kind == memStatic || seen[x.mem]:
			continue
		case x.mem.static() || c.existed(x.mem):
			list = append(list, x.mem)
		default:
			seen[x.mem] = true
			list = append(list, c.older(slices.Concat(x.mem.contents()...), seen)...)
		}
	}
	return list
}

func newHappening(in *interpreter, c *watched, results [][]pointer, panicked bool) *happening {
	h := &happening{watched: c, public: in.public(), after: make(map[*memory]bool)}
	if !panicked {
		for i, r := range c.fn.Type().Results() {
			h.results = append(h.results, wordsOf(r.Type, results[i])...)
		}
	}
	for i, vals := range c.inputs {
		now := make(map[*memory]bool)
		reachable(now, vals...)
		for mem := range now {
			h.after[mem] = true
			if h.public[mem] {
				h.open |= inputBit(int32(i))
			}
		}
	}
	for mem, old := range c.before {
		o := oldStorage{mem: mem, published: h.public[mem] && !c.public[mem]}
		if o.published {
			o.through = h.ways(mem)
		}
		for w, vals := range mem.contents() {
			for _, x := range vals {
				if x.mem == nil || w < len(old) && slices.ContainsFunc(old[w], func(y pointer) bool { return y.mem == x.mem }) {
					continue
				}
				o.changed = true
				if c.existed(x.mem) {
					o.direct = append(o.direct, x.mem)
				} else {
					o.within = append(o.within, c.older([]pointer{x}, make(map[*memory]bool))...)
				}
			}
		}
		if o.changed || o.published {
			h.olds = append(h.olds, o)
		}
	}
	return h
}

// ways returns the inputs with storage that led to mem before the call or
// leads there now.
func (h *happening) ways(mem *memory) (from [2]uint64) {
	for holder, old := range h.before {
		found := map[*memory]bool{holder: true}
		reachable(found, slices.Concat(old...)...)
		reachable(found, slices.Concat(holder.contents()...)...)
		if found[mem] {
			set := h.from(holder)
			from[0] |= set[0]
			from[1] |= set[1]
		}
	}
	return from
}

// any reports whether f holds for the effect on one of the inputs in from.
func (sum *summary) any(from [2]uint64, f func(e *effect) bool) bool {
	found := false
	for level, set := range from {
		eachInput(set, len(sum.inputs), func(i int) { found = found || f(&sum.inputs[i][level]) })
	}
	return found
}

// known reports whether others could reach mem before the call, or can now. The
// function may have taken it from a package-level variable.
func (h *happening) known(mem *memory) bool { return h.watched.public[mem] || h.public[mem] }

// names reports whether o, an origin in sum, accounts for mem, which existed
// before the call. To the caller, unknown storage is what others have, and what
// it has given to others itself, with this call or earlier. If mem is a plain
// function, nothing tells which of the storage that o names had it.
func (h *happening) names(sum *summary, o *origin, mem *memory) bool {
	if mem.static() {
		return *o != origin{}
	}
	from := h.from(mem)
	return o.inputs[0]&from[0] != 0 || o.inputs[1]&from[1] != 0 ||
		o.unknown && (h.known(mem) || sum.any(h.ways(mem), func(e *effect) bool { return e.causes != 0 || e.into|e.within != 0 }))
}

// breaks says which promise of sum the function did not keep, if any.
func (h *happening) breaks(sum *summary) string {
	if len(sum.inputs) != len(h.inputs) {
		return "has another number of inputs"
	}
	for _, o := range h.olds {
		if o.published && !sum.any(o.through, func(e *effect) bool {
			return e.causes != 0 || (e.into|e.within)&(h.open|1<<unknownInput) != 0
		}) {
			return "publishes storage"
		}
		from := h.from(o.mem)
		if o.changed && !sum.meddles && !sum.any(from, func(e *effect) bool { return e.linked }) {
			return "changes storage"
		}
		holders := from[0] | from[1]
		for _, x := range o.direct {
			if !h.known(x) && !sum.any(h.from(x), func(e *effect) bool { return e.causes != 0 || e.into&holders != 0 }) {
				return "stores an operand"
			}
		}
		for _, x := range o.within {
			if !x.static() && !h.known(x) && !sum.any(h.from(x), func(e *effect) bool {
				return e.causes != 0 || (e.into|e.within)&holders != 0
			}) {
				return "stores an operand in new storage"
			}
		}
	}
	if h.results == nil {
		return ""
	}
	if len(sum.results) != len(h.results) {
		return "has another number of results"
	}
	inner := make([]map[*memory]bool, len(h.results))
	for k, vals := range h.results {
		inner[k] = make(map[*memory]bool)
		for _, x := range vals {
			if x.mem != nil {
				reachable(inner[k], slices.Concat(x.mem.contents()...)...)
			}
		}
	}
	for k, vals := range h.results {
		r := &sum.results[k]
		for _, x := range vals {
			switch {
			case x.mem == nil || x.mem.kind == memStatic:
				continue
			case x.mem.static():
				if !r.fresh && r.with == 0 && r.origin == (origin{}) {
					return fmt.Sprintf("returns a function, not nil, as result %d", k)
				}
				continue
			case h.existed(x.mem):
				if !h.names(sum, &r.origin, x.mem) {
					return fmt.Sprintf("returns older storage as result %d", k)
				}
				continue
			case !r.fresh && r.with == 0:
				if !r.unknown {
					return fmt.Sprintf("returns new storage as result %d", k)
				}
				continue // others are responsible for it and for what it leads to
			}
			for _, mem := range h.older(slices.Concat(x.mem.contents()...), map[*memory]bool{x.mem: true}) {
				// If r.unknown is set, the new storage can be what others
				// are responsible for, and so is what it leads to.
				if !h.names(sum, &r.keeps, mem) && !(r.unknown && h.names(sum, &origin{unknown: true}, mem)) {
					return fmt.Sprintf("returns storage that leads to older storage as result %d", k)
				}
			}
			// The caller does not release it, or only if the callee says that
			// it has to. The callee may say otherwise only of what others are
			// responsible for.
			if !r.fresh || r.unplanned || r.mixed() && (!sum.told(int32(k)) || r.unknown) {
				continue
			}
			if h.public[x.mem] || h.after[x.mem] {
				return fmt.Sprintf("leaves others a way to result %d", k)
			}
			if inner[k][x.mem] && !r.cyclic {
				return fmt.Sprintf("returns storage that leads to itself as result %d", k)
			}
			for j, others := range h.results {
				same := slices.ContainsFunc(others, func(y pointer) bool { return y.mem == x.mem })
				if j != k && (same || inner[j][x.mem]) && sum.results[j].with&inputBit(int32(k)) == 0 {
					return fmt.Sprintf("returns the storage of result %d also with result %d", k, j)
				}
			}
		}
	}
	return ""
}

// TestContract compares the summaries, without outlines, with what the
// functions do in the interpreter. The summaries of functions in other packages
// are those from the export data. No caller has to show a mistake.
//
// The test also makes errors in the summaries, and finds out which of them a run
// shows. The log has the numbers. For the others the summary is more cautious
// than these runs, or they concern what the test does not look at, such as
// calls of function values.
func TestContract(t *testing.T) {
	faults, broken := checkContract(t, analyze(load(t)))
	if len(broken) == 0 {
		t.Error("no run depends on the summaries")
	}
	total, found := make(map[string]int), make(map[string]int)
	for id, name := range faults {
		total[name]++
		if broken[id] {
			found[name]++
		}
	}
	for _, name := range slices.Sorted(maps.Keys(total)) {
		t.Logf("%-28s %5d errors, %5d found", name, total[name], found[name])
	}
}

// A fault is error number n that eachFault makes in the summary of fn.
type fault struct {
	fn *ir.Func
	n  int
}

// checkContract checks the summaries that p uses. It returns the names of all
// errors in summaries of functions that ran, and which of them it finds.
func checkContract(t *testing.T, p *program) (faults map[fault]string, broken map[fault]bool) {
	t.Helper()
	sums := make(map[*ir.Func]*summary)
	for fn, r := range p.results {
		if r.solved != nil {
			sums[fn] = &r.solved.effect
		}
	}
	if *splitParts != 0 {
		for fn, sum := range p.imports {
			sums[local(fn)] = sum
		}
	}
	faults, broken = make(map[fault]string), make(map[fault]bool)
	calls, bad := 0, 0
	for _, fn := range randomFunctions(p.funcs) {
		for seed := range int64(runsPerFunc) {
			w := &watcher{after: func(in *interpreter, c *watched, results [][]pointer, panicked bool) {
				sum := sums[c.fn]
				if sum == nil || c.opaque {
					return
				}
				calls++
				h := newHappening(in, c, results, panicked)
				if problem := h.breaks(sum); problem != "" {
					if bad++; bad <= 4 {
						t.Errorf("%v, seed %d: %v %s\n%s\n%s", fn, seed, c.fn, problem, flat(sum), source(fn))
					}
					return
				}
				wrong := *sum
				wrong.inputs, wrong.results = slices.Clone(sum.inputs), slices.Clone(sum.results)
				n := 0
				eachFault(&wrong, func(name string) {
					id := fault{c.fn, n}
					n++
					faults[id] = name
					if !broken[id] && h.breaks(&wrong) != "" {
						broken[id] = true
					}
				})
			}}
			watch(fn, seed, w)
		}
	}
	t.Logf("%d calls", calls)
	if bad != 0 {
		t.Errorf("%d calls do not keep a promise", bad)
	}
	return faults, broken
}
