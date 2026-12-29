// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"fmt"
	"math/rand"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// runsPerFunc is the number of random paths and arguments for each
// random function.
const runsPerFunc = 60

// A run is one execution of a random function by the interpreter.
type run struct {
	fn        *ir.Func
	seed      int64
	log       []int32
	choices   []choice
	tosses    string // outcomes of the variable coin
	unordered bool   // compiled code may take another path
	generic   bool   // it got to a function that has a dictionary
	dynamic   bool   // and there to a type that is only in the dictionary
	outcome   string
	held      string // a temporary that is not cleared in time
}

// randomFunctions returns the declared functions to run, without closures
// and the wrappers of deferred calls. The generic ones among the random
// functions run as part of others.
func randomFunctions(fns []*ir.Func) []*ir.Func {
	return slices.DeleteFunc(slices.Clone(fns), func(fn *ir.Func) bool {
		return !strings.HasPrefix(fn.Sym().Name, "random") || strings.Contains(fn.Sym().Name, ".")
	})
}

var callsRandom = regexp.MustCompile(`(random|generic)\d+`)

// source returns the text of a random function and of those it calls,
// with line numbers.
func source(fn *ir.Func) string {
	lines := strings.Split(randomProgram(*randomSeed, *randomFuncs), "\n")
	var b strings.Builder
	print := func(name string) (calls []string) {
		i := slices.IndexFunc(lines, func(s string) bool {
			return strings.HasPrefix(s, "func "+name+"(") || strings.HasPrefix(s, "func "+name+"[")
		})
		for ; i >= 0 && i < len(lines); i++ {
			fmt.Fprintf(&b, "%d\t%s\n", i+1, lines[i])
			if lines[i] == "}" {
				break
			}
			calls = append(calls, callsRandom.FindAllString(lines[i], -1)...)
		}
		return calls
	}
	name := fn.Sym().Name
	calls := print(name)
	slices.Sort(calls)
	for _, call := range slices.Compact(calls) {
		if call != name {
			print(call)
		}
	}
	return b.String()
}

func paramTypes(fn *ir.Func) []*types.Type {
	var list []*types.Type
	for _, p := range fn.Type().Params() {
		list = append(list, p.Type)
	}
	return list
}

// outcome logs how a call ended.
func (w *world) outcome(results [][]pointer, panicked bool) {
	if panicked {
		w.log = append(w.log, logPanic)
		return
	}
	for _, vals := range results {
		w.log = append(w.log, logResult)
		w.values(vals)
	}
}

// interpret executes fn directly, followed by the goroutines it starts.
// It returns nil if that takes too long, or blocks.
func interpret(fn *ir.Func, seed int64) (r *run) {
	defer func() {
		if e := recover(); e != nil {
			if _, ok := e.(abandoned); !ok {
				panic(e)
			}
			r = nil
		}
	}()
	in := &interpreter{world: newWorld(), rand: rand.New(rand.NewSource(seed))}
	args := in.arguments(rand.New(rand.NewSource(seed)), paramTypes(fn))
	results, panicked := in.call(fn, nil, args, nil)
	in.outcome(results, panicked)
	for len(in.spawned) != 0 {
		f := in.spawned[0]
		in.spawned = in.spawned[1:]
		if f.mem == nil {
			continue
		}
		_, panicked := in.call(f.mem.fn, f.mem, nil, nil)
		in.outcome(nil, panicked)
	}
	return &run{fn, seed, in.log, in.choices, in.tosses.String(), in.unordered, in.generic, in.dynamic, in.describe(fn, args, results, panicked), in.held}
}

// replay executes the graph of r.fn along the same path. It returns the
// violations of the plan, and how the graph differs from the interpreter
// if it does.
func replay(r *run, plans map[*ir.Func]*solver, graphs map[*ir.Func]*Graph, stats *planStats) (errs []string, diff string) {
	m := &machine{world: newWorld(), plans: plans, graphs: graphs, choices: r.choices, stats: stats}
	defer func() {
		switch e := recover().(type) {
		case nil:
		case mismatch:
			errs, diff = m.errs, string(e)
		case runtime.Error:
			if graphs == nil {
				panic(e)
			}
			// A graph made wrong on purpose, such as one that sets the
			// element of a map entry before the key.
			errs, diff = m.errs, e.Error()
		default:
			panic(e)
		}
	}()
	args := m.arguments(rand.New(rand.NewSource(r.seed)), paramTypes(r.fn))
	results, panicked := m.call(r.fn, nil, args, nil)
	m.outcome(results, panicked)
	for len(m.spawned) != 0 {
		f := m.spawned[0]
		m.spawned = m.spawned[1:]
		if f.mem == nil {
			continue
		}
		_, panicked := m.call(f.mem.fn, f.mem, nil, nil)
		m.outcome(nil, panicked)
	}
	diff = compareLogs(m.log, r.log)
	if diff != "" && m.failed != "" {
		diff += "; last panic at " + m.failed
	}
	return m.errs, diff
}

// compareLogs returns the first entry that differs, or "".
func compareLogs(got, want []int32) string {
	if slices.Equal(got, want) {
		return ""
	}
	entry := func(log []int32, i int) string {
		if i >= len(log) {
			return "nothing"
		}
		size := 0
		switch log[i] {
		case logAlloc:
			return fmt.Sprintf("alloc %d", log[i+1])
		case logUse:
			return fmt.Sprintf("use of map %d", log[i+1])
		case logPanic:
			return "panic"
		case logResult:
			size = 1
		default:
			size = 4
		}
		name := map[int32]string{logLoad: "load", logStore: "store", logResult: "result"}[log[i]]
		return fmt.Sprintf("%s %v %v", name, log[i+1:i+size], log[i+size+1:i+size+1+int(log[i+size])])
	}
	for i, n := 0, 0; ; n++ {
		g, w := entry(got, i), entry(want, i)
		if g != w {
			return fmt.Sprintf("step %d: graph has %s, want %s", n, g, w)
		}
		switch want[i] {
		case logAlloc, logUse:
			i += 2
		case logPanic:
			i++
		case logResult:
			i += 2 + int(want[i+1])
		default:
			i += 5 + int(want[i+4])
		}
	}
}

// eachRun calls f for the runs of all random functions. If f returns
// false it skips the other runs of the function.
func eachRun(fns []*ir.Func, f func(*run) bool) {
	for _, fn := range randomFunctions(fns) {
		for i := range runsPerFunc {
			if r := interpret(fn, int64(i)); r != nil && !f(r) {
				break
			}
		}
	}
}

func plansOf(t *testing.T, p *program) map[*ir.Func]*solver {
	plans := make(map[*ir.Func]*solver)
	for _, r := range p.order {
		if r.failed == nil {
			plans[r.fn] = r.solved
		} else if callsRandom.MatchString(r.fn.Sym().Name) {
			t.Fatalf("%v is not analyzed: %v: %v", r.fn, ir.Line(r.failed.node), r.failed.why)
		}
	}
	return plans
}

// TestDifferential compares the graphs with direct execution of the IR,
// and checks that the plans for all storage are safe and complete. It also
// checks that the owner mode of package walk clears the temporaries.
func TestDifferential(t *testing.T) {
	fns := load(t)
	start := time.Now()
	p := analyze(fns)
	plans := plansOf(t, p)
	t.Logf("analysis took %v", time.Since(start))

	var stats planStats
	runs, genericRuns := 0, 0
	generic, dynamic := make(map[*ir.Func]bool), make(map[*ir.Func]bool)
	bad := make(map[string][]string)
	fail := func(what string, r *run, errs ...string) {
		if bad[what] = append(bad[what], r.fn.Sym().Name); len(bad[what]) <= 4 {
			t.Errorf("%s of %v, seed %d: %s\n%s", what, r.fn, r.seed, strings.Join(errs, "\n\t"), source(r.fn))
		}
	}
	eachRun(fns, func(r *run) bool {
		runs++
		if r.generic {
			genericRuns++
			generic[r.fn] = true
		}
		if r.dynamic {
			dynamic[r.fn] = true
		}
		errs, diff := replay(r, plans, nil, &stats)
		if diff != "" {
			fail("graph", r, diff)
		} else if len(errs) != 0 {
			fail("plan", r, errs...)
		} else if r.held != "" {
			fail("temporary", r, r.held)
		}
		return diff == "" && len(errs) == 0 && r.held == ""
	})
	for what, list := range bad {
		t.Errorf("wrong %s in %d functions: %s", what, len(list), strings.Join(list, " "))
	}

	var classes [numClasses]int
	for _, r := range p.reports() {
		if !r.frame {
			classes[r.class]++
		}
	}
	t.Logf("%d functions, %d runs, sites by class %v, plan %+v", len(plans), runs, classes, stats)
	if *randomFuncs >= 400 && (stats.releases == 0 || stats.exits == 0 || stats.parks == 0 || stats.takeovers == 0 || stats.returns == 0 || stats.acquired == 0 || stats.toldNew == 0 || stats.toldOld == 0) {
		t.Errorf("part of the plan is never used: %+v", stats)
	}
	t.Logf("of %d random functions, %d get to generic code, and %d of these to a type from a dictionary; %d runs get to generic code",
		len(randomFunctions(fns)), len(generic), len(dynamic), genericRuns)
	if *randomFuncs >= 400 && (len(generic) == 0 || len(dynamic) == 0) {
		t.Error("the runs leave out generic code")
	}
}
