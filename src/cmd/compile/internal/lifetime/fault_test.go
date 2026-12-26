// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"iter"
	"math/rand"
	"regexp"
	"slices"
	"strconv"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// The differential test is worth only as much as the errors it finds.
// The tests in this file make errors on purpose.
//
// With -short, they still make every error and fail if one is not found, but
// they leave out most runs: the search for an error ends at the first function
// that shows it, so the log does not tell how many do. Of the functions of the
// random program, only the first shortFuncs are used. Where there should be
// nothing to find, only one function in shortSample runs. TestDifferential and
// TestOutlines run all functions without errors in either mode.

const (
	shortFuncs  = 100
	shortSample = 5
)

var numbered = regexp.MustCompile(`^(?:random|generic)(\d+)`)

// leftOut reports whether the tests in this file do without fn because of
// -short. No function that they use calls fn: a function of the random program
// calls only itself and earlier ones, and other functions call none of them.
func leftOut(fn *ir.Func) bool {
	m := numbered.FindStringSubmatch(fn.Sym().Name)
	if !testing.Short() || m == nil {
		return false
	}
	n, err := strconv.Atoi(m[1])
	return err != nil || n >= shortFuncs
}

// searched returns the random functions to run for a fault, each in a list of
// its own. The caller counts in found the functions that show the fault. If
// none is set there is no fault.
func searched(fns []*ir.Func, none bool, found *int) iter.Seq[[]*ir.Func] {
	return func(yield func([]*ir.Func) bool) {
		list := slices.DeleteFunc(randomFunctions(fns), leftOut)
		if testing.Short() {
			// The functions of testdata/forms.go come last. They are few, and
			// written to show such errors.
			slices.Reverse(list)
		}
		for i, fn := range list {
			if testing.Short() {
				if *found != 0 {
					return
				}
				if none && i%shortSample != 0 {
					continue
				}
			}
			if !yield([]*ir.Func{fn}) {
				return
			}
		}
	}
}

// cloneGraph copies the blocks of g, but not the events.
func cloneGraph(g *Graph) *Graph {
	c := *g
	c.Blocks = make([]*Block, len(g.Blocks))
	for i, b := range g.Blocks {
		d := *b
		d.Events = slices.Clone(b.Events)
		c.Blocks[i] = &d
	}
	for _, b := range c.Blocks {
		b.Succs = slices.Clone(b.Succs)
		for i, s := range b.Succs {
			b.Succs[i] = c.Blocks[s.ID]
		}
	}
	c.Entry, c.Fail = c.Blocks[g.Entry.ID], c.Blocks[g.Fail.ID]
	if g.Caught != nil {
		c.Caught = c.Blocks[g.Caught.ID]
	}
	return &c
}

// TestGraphFaults checks that wrong graphs do not follow the interpreter.
func TestGraphFaults(t *testing.T) {
	fns := load(t)
	plans := plansOf(t, analyze(fns))
	rnd := rand.New(rand.NewSource(1))

	// Each fault changes one event if it can.
	faults := []struct {
		name  string
		wrong func(b *Block, i int) bool
	}{
		{"missing store", func(b *Block, i int) bool {
			if b.Events[i].Op != OpStore {
				return false
			}
			b.Events = slices.Delete(b.Events, i, i+1)
			return true
		}},
		{"missing failure", func(b *Block, i int) bool {
			if e := *b.Events[i]; e.Fail && (e.Op == OpLoad || e.Op == OpStore) {
				e.Fail = false
				b.Events[i] = &e
				return true
			}
			return false
		}},
		{"order", func(b *Block, i int) bool {
			ops := []Op{OpLoad, OpStore, OpCall, OpAlloc}
			if i == 0 || !slices.Contains(ops, b.Events[i].Op) || !slices.Contains(ops, b.Events[i-1].Op) {
				return false
			}
			b.Events[i-1], b.Events[i] = b.Events[i], b.Events[i-1]
			return true
		}},
		{"condition", func(b *Block, i int) bool {
			if i != 0 || b.Dispatch || len(b.Succs) != 2 || b.Succs[0] == b.Succs[1] {
				return false
			}
			b.Succs[0], b.Succs[1] = b.Succs[1], b.Succs[0]
			return true
		}},
	}
	for _, fault := range faults {
		t.Run(fault.name, func(t *testing.T) {
			graphs := make(map[*ir.Func]*Graph)
			for _, fn := range randomFunctions(fns) {
				g := cloneGraph(plans[fn].Graph)
				var at []func() bool
				for _, b := range g.Blocks {
					for i := range b.Events {
						at = append(at, func() bool { return fault.wrong(b, i) })
					}
				}
				rnd.Shuffle(len(at), func(i, j int) { at[i], at[j] = at[j], at[i] })
				if slices.ContainsFunc(at, func(f func() bool) bool { return f() }) {
					graphs[fn] = g
				}
			}
			found := 0
			for list := range searched(fns, false, &found) {
				eachRun(list, func(r *run) bool {
					if graphs[r.fn] == nil {
						return false
					}
					_, diff := replay(r, plans, map[*ir.Func]*Graph{r.fn: graphs[r.fn]}, new(planStats))
					if diff != "" {
						found++
					}
					return diff == ""
				})
			}
			t.Logf("found in %d of %d functions", found, len(graphs))
			if found == 0 {
				t.Error("fault not found")
			}
		})
	}
}

// solveAgain repeats the analysis of the functions of p with the graphs that
// prepare returns. A function sees the summaries of its callees as change
// returns them.
func solveAgain(p *program, change func(*summary) *summary, prepare func(*ir.Func, *Graph) (*Graph, *liveness)) map[*ir.Func]*solver {
	plans := make(map[*ir.Func]*solver)
	// A solver expects one outline for each callee, not a new one for each
	// visit of a call.
	changed := make(map[*ir.Func]*summary)
	resolve := func(fn *ir.Func) (*summary, cause) {
		if changed[fn] == nil {
			if v := plans[fn]; v != nil {
				changed[fn] = change(&v.effect)
			} else if fn != nil && fn.Sym().Pkg != types.LocalPkg {
				changed[fn] = change(importedSummary(fn, p.layouts))
			} else {
				return nil, causeRecursive
			}
		}
		return changed[fn], 0
	}
	for _, r := range p.order {
		if r.failed == nil && !leftOut(r.fn) {
			g, live := prepare(r.fn, r.solved.Graph)
			plans[r.fn] = solve(g, live, resolve)
		}
	}
	return plans
}

// TestOutlineFaults checks that a caller whose callees have wrong outlines
// gets a wrong outline itself, and that the watcher finds that. The callees'
// own outlines are as they were.
func TestOutlineFaults(t *testing.T) {
	fns := load(t)
	p := analyze(fns)

	external := func(d *outlined) bool { return d.kind == objExternal && !d.isUnknown() }
	faults := []struct {
		name   string
		none   bool // not a fault, but a check of the test
		object func(sum *summary, d *outlined)
		result func(list []wordAddr) []wordAddr
	}{
		{name: "nothing", none: true},
		{name: "operands that become shared", object: func(_ *summary, d *outlined) {
			if external(d) {
				d.shared = 0
			}
		}},
		{name: "new objects that are shared", object: func(_ *summary, d *outlined) {
			if d.isMade() {
				d.shared = 0
			}
		}},
		{name: "stores after sharing", object: func(_ *summary, d *outlined) { d.stores.shared = 0 }},
		{name: "stores after lending", object: func(_ *summary, d *outlined) { d.stores.lent = 0 }},
		{name: "stores in operands", object: func(_ *summary, d *outlined) {
			if external(d) {
				d.cells = make([][]wordAddr, len(d.cells))
			}
		}},
		{name: "contents of new objects", object: func(_ *summary, d *outlined) {
			if d.isMade() {
				d.cells = make([][]wordAddr, len(d.cells))
			}
		}},
		{name: "values in interfaces", object: func(sum *summary, d *outlined) {
			if external(d) && d.depth == 1 && d.typ != nil && sum.types[d.input] == nil {
				d.shared, d.cells = 0, make([][]wordAddr, len(d.cells))
			}
		}},
		{name: "storage behind operands", object: func(_ *summary, d *outlined) {
			if external(d) && d.depth > 1 {
				d.shared, d.cells = 0, make([][]wordAddr, len(d.cells))
			}
		}},
		{name: "results with several values", result: func(list []wordAddr) []wordAddr { return list[:min(len(list), 1)] }},
	}
	for _, fault := range faults {
		t.Run(fault.name, func(t *testing.T) {
			change := func(sum *summary) *summary {
				if sum.out == nil {
					return sum
				}
				c := *sum
				c.out = &outline{objects: slices.Clone(sum.out.objects), results: slices.Clone(sum.out.results)}
				for i := range c.out.objects {
					if fault.object != nil {
						fault.object(sum, &c.out.objects[i])
					}
				}
				for i, list := range c.out.results {
					if fault.result != nil {
						c.out.results[i] = fault.result(list)
					}
				}
				return &c
			}
			plans := solveAgain(p, change, func(_ *ir.Func, g *Graph) (*Graph, *liveness) { return g, g.liveness() })
			found := 0
			outlines := outlinesOf(plans)
			for list := range searched(fns, fault.none, &found) {
				eachWatch(list, outlines, new(outlineStats), func(fn *ir.Func, seed int64, problem string) {
					if found++; found == 1 {
						t.Logf("%v: %s", fn, problem)
					}
				})
			}
			t.Logf("found in %d functions", found)
			if (found == 0) != fault.none {
				t.Errorf("found the fault in %d functions", found)
			}
		})
	}
}

// TestSolverFaults checks that an analysis that overlooks something makes
// plans that fail.
func TestSolverFaults(t *testing.T) {
	fns := load(t)
	p := analyze(fns)

	same := func(sum *summary) *summary { return sum }
	without := func(drop func(*Event) bool) func(*Graph) {
		return func(g *Graph) {
			for _, b := range g.Blocks {
				b.Events = slices.DeleteFunc(b.Events, drop)
			}
		}
	}
	faults := []struct {
		name    string
		none    bool // not a fault, but a check of the test
		graph   func(*Graph)
		live    func(*liveness)
		summary func(*summary) *summary
	}{
		{name: "nothing", none: true, summary: same},
		{
			// The effects in a summary have to be right by themselves.
			name: "no outlines",
			none: true,
			summary: func(sum *summary) *summary {
				c := *sum
				c.out = nil
				return &c
			},
		},
		{
			name: "failures",
			graph: func(g *Graph) {
				g.Fail = &Block{ID: len(g.Blocks)}
				g.Blocks = append(g.Blocks, g.Fail)
			},
			summary: same,
		},
		{
			name: "deferred calls",
			graph: func(g *Graph) {
				for _, b := range g.Blocks {
					if b.Dispatch {
						b.Succs = b.Succs[len(b.Succs)-1:]
					}
				}
			},
			summary: same,
		},
		{
			name: "loops",
			graph: func(g *Graph) {
				order := newWorklist(g).order
				for _, b := range g.Blocks {
					b.Succs = slices.DeleteFunc(b.Succs, func(s *Block) bool { return order[s.ID] <= order[b.ID] })
				}
			},
			summary: same,
		},
		{
			name: "later uses",
			live: func(l *liveness) {
				for _, block := range l.after {
					for _, set := range block {
						clear(set)
					}
				}
			},
			summary: same,
		},
		{
			name: "elements of arrays",
			graph: func(g *Graph) {
				g.Slots = slices.Clone(g.Slots)
				for i, slot := range g.Slots {
					c, words := *slot, *slot.words
					words.count = slices.Repeat([]int64{1}, len(words.words))
					c.words = &words
					g.Slots[i] = &c
				}
			},
			summary: same,
		},
		{
			name: "strings returned by a concatenation",
			graph: without(func(e *Event) bool {
				op := e.Node.Op()
				return e.Op == OpCopy && (op == ir.OADDSTR || op == ir.OASOP) && e.Maybe && !e.Move
			}),
			summary: same,
		},
		{
			name: "conversions without a copy",
			graph: without(func(e *Event) bool {
				op := e.Node.Op()
				return e.Op == OpCopy && (op == ir.OSTR2BYTES || op == ir.OBYTES2STR) && !e.Maybe
			}),
			summary: same,
		},
		{
			name:    "maps in use by a loop",
			graph:   without(func(e *Event) bool { return e.Op == OpUse && e.Node.Op() == ir.ORANGE }),
			summary: same,
		},
		{
			name: "calls of function values by callees",
			summary: func(sum *summary) *summary {
				c := *sum
				c.inputs = slices.Clone(sum.inputs)
				for i := range c.inputs {
					for level := range c.inputs[i] {
						c.inputs[i][level].called = false
					}
				}
				return &c
			},
		},
		{
			name: "writes that no input shows",
			summary: func(sum *summary) *summary {
				c := *sum
				c.meddles = false
				return &c
			},
		},
		{
			name: "deferred calls that recover",
			summary: func(sum *summary) *summary {
				c := *sum
				c.recovers = false
				return &c
			},
		},
		{
			name: "results that are not always new",
			summary: func(sum *summary) *summary {
				c := *sum
				c.results = slices.Clone(sum.results)
				for i := range c.results {
					// The callee has no plan for the new storage in such a
					// result, which tells the caller the same.
					if r := &c.results[i]; r.mixed() {
						r.origin, r.with, r.unplanned = origin{}, 0, false
					}
				}
				return &c
			},
		},
		{
			// This matters where the outline does not say it.
			name: "what new results refer to",
			summary: func(sum *summary) *summary {
				c := *sum
				c.out = nil
				c.results = slices.Clone(sum.results)
				for i := range c.results {
					c.results[i].keeps = origin{}
				}
				return &c
			},
		},
		{
			name: "effects of calls",
			summary: func(sum *summary) *summary {
				c := *sum
				c.inputs = make([]inputEffect, len(sum.inputs))
				return &c
			},
		},
		{
			name: "origins of results",
			summary: func(sum *summary) *summary {
				c := *sum
				c.results = slices.Clone(sum.results)
				for i := range c.results {
					c.results[i].origin = origin{}
					c.results[i].with = 0
				}
				return &c
			},
		},
	}
	for _, fault := range faults {
		t.Run(fault.name, func(t *testing.T) {
			graphs := make(map[*ir.Func]*Graph)
			plans := solveAgain(p, fault.summary, func(fn *ir.Func, g *Graph) (*Graph, *liveness) {
				graphs[fn] = g
				g = cloneGraph(g)
				if fault.graph != nil {
					fault.graph(g)
				}
				live := g.liveness()
				if fault.live != nil {
					fault.live(live)
				}
				return g, live
			})
			found := 0
			for list := range searched(fns, fault.none, &found) {
				eachRun(list, func(r *run) bool {
					errs, diff := replay(r, plans, graphs, new(planStats))
					if diff != "" && len(errs) == 0 {
						// The graphs are right. Only a variable that ends too
						// early makes a difference, and that is an error.
						t.Fatalf("%v: %s", r.fn, diff)
					}
					if len(errs) != 0 {
						if found++; found == 1 {
							t.Logf("%v: %s", r.fn, errs[0])
						}
					}
					return len(errs) == 0
				})
			}
			t.Logf("found in %d functions", found)
			if (found == 0) != fault.none {
				t.Errorf("found the fault in %d functions", found)
			}
		})
	}
}
