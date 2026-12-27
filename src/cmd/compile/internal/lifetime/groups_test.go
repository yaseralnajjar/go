// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"fmt"
	"math/rand"
	"regexp"
	"slices"
	"strings"
	"testing"

	"cmd/compile/internal/ir"
)

// The functions of the random program call only themselves and earlier ones. The
// groups that follow it have functions that call each other.

// randomGroups returns n groups of 2 to 5 functions. In one half of the groups,
// only one function does something with its operands that a caller has to know. The
// functions of the other half have the same statements as the random program.
func randomGroups(seed int64, n int) string {
	g := &generator{Rand: rand.New(rand.NewSource(seed)), out: new(strings.Builder)}
	out := g.out
	for i := range n {
		size := 2 + g.Intn(4)
		g.out = new(strings.Builder)
		if i%2 == 0 {
			g.oneEffect(size)
		} else {
			g.mutual(size)
		}
		out.WriteString(groupMember.ReplaceAllString(g.out.String(), fmt.Sprintf("randomGroup%dF$1", i)))
	}
	return out.String()
}

// groupMember matches the name of a function while its group is written. The
// methods of the generator need such names.
var groupMember = regexp.MustCompile(`\brandom(\d+)\b`)

// effects are what one function of a group does. Its operands are p and q.
var effects = []string{
	"global = p",
	"if p != nil {\n\t\tglobal = p.next\n\t}",
	"hook = func(*node) *node { return p }",
	"go func() { _ = p.v }() // go",
	"if q != nil {\n\t\tq.next = p\n\t}",
	"if q != nil {\n\t\tq.next = &node{next: p}\n\t}",
	"if p != nil && q != nil {\n\t\tp.next = q.next\n\t}",
	"if coin {\n\t\treturn p\n\t}",
	"if coin {\n\t\treturn &node{next: p}\n\t}",
	"if coin {\n\t\treturn new(node)\n\t}",
	"if p != nil && coin {\n\t\treturn p.next\n\t}",
	"if coin {\n\t\tpanic(p)\n\t}",
}

// oneEffect writes a group that calls each other in a circle, and sometimes
// otherwise. So one function has the effect itself, and in the others it is up to
// 4 calls away. The order of the functions has nothing to do with that.
func (g *generator) oneEffect(size int) {
	circle := g.Perm(size)
	who, effect := g.Intn(size), g.pick(effects...)
	for j := range size {
		next := circle[(slices.Index(circle, j)+1)%size]
		callee := func() string {
			if g.Intn(4) == 0 {
				return fmt.Sprintf("random%d", g.Intn(size))
			}
			return fmt.Sprintf("random%d", next)
		}
		fmt.Fprintf(g.out, "\nfunc random%d(p, q *node) (r *node) {\n", j)
		if j == who {
			g.line("%s", effect)
		}
		g.line("if coin {")
		g.line("\tr = %s(%s)", callee(), g.pick("p, q", "p, q", "p, q", "q, p"))
		g.line("}")
		for range 1 + g.Intn(2) {
			g.ownOperand(callee())
		}
		g.line("return")
		g.out.WriteString("}\n")
	}
}

// ownOperand writes a call of function f with new storage as an operand, and a use
// of the storage that would come too late if the caller did not know what f does.
func (g *generator) ownOperand(f string) {
	x, y := g.name(), g.name()
	g.line("if coin {")
	g.depth++
	g.line("%s := &node{v: 1}", x)
	switch g.Intn(9) {
	case 0:
		g.line("%s := %s(%s, q)", y, f, x)
		g.line("%s = nil", x)
		g.line("if %s != nil {", y)
		g.line("\t%s.v = 1", y)
		g.line("}")
	case 1:
		g.line("%s(%s, q)", f, x)
		g.line("%s.v = 1", x)
	case 2:
		g.line("%s(p, %s)", f, x)
		g.line("if %s.next != nil {", x)
		g.line("\t%s.next.v = 1", x)
		g.line("}")
	case 3:
		g.line("%s := &node{next: %s}", y, x)
		g.line("%s = nil", x)
		g.line("%s(%s, q)", f, y)
		g.line("if %s.next != nil {", y)
		g.line("\t%s.next.v = 1", y)
		g.line("}")
	case 4:
		g.line("defer %s(%s, q)", f, x)
	case 5:
		g.line("func() { r = %s(%s, q) }()", f, x)
	case 6:
		g.line("for coin {")
		g.line("\t%s = %s(%s, q)", x, f, x)
		g.line("}")
	case 7:
		g.line("%s.next = %s(new(node), %s)", x, f, x)
		g.line("if %s.next != nil {", x)
		g.line("\t%s.next.v = 1", x)
		g.line("}")
	case 8:
		// Only the other operand leads to x afterwards.
		g.line("%s := new(node)", y)
		g.line("%s(%s, %s)", f, x, y)
		g.line("%s = nil", x)
		g.line("if %s.next != nil {", y)
		g.line("\t%s.next.v = 1", y)
		g.line("}")
	}
	g.depth--
	g.line("}")
}

// mutual writes a group of functions like those of the random program. Each of
// them calls another one of the group, or itself.
func (g *generator) mutual(size int) {
	g.funcs = nil
	for range size {
		g.funcs = append(g.funcs, signature{
			param:  []kind{kStr, kFun, kAny, kSlice, kElem, kMap, kChan, kBytes}[g.Intn(8)],
			three:  g.Intn(2) == 0,
			result: []kind{kNode, kNode, kStr, kFun, kAny, kSlice, kMap, kBytes}[g.Intn(8)],
			two:    g.Intn(2) == 0,
		})
	}
	for j, sig := range g.funcs {
		g.vars = [numKinds][]string{kNode: {"p", "q", "r"}}
		g.results, g.named = []kind{kNode}, true
		params, results := "p, q *node", "r *node"
		if sig.three {
			params += ", t " + kindTypes[sig.param]
			g.vars[sig.param] = append(g.vars[sig.param], "t")
		}
		if sig.two {
			results += ", s " + kindTypes[sig.result]
			g.vars[sig.result] = append(g.vars[sig.result], "s")
			g.results = append(g.results, sig.result)
		}
		fmt.Fprintf(g.out, "\nfunc random%d(%s) (%s) {\n", j, params, results)
		g.stmts(1 + g.Intn(3))
		g.line("if coin {")
		vars := g.vars
		g.depth++
		g.callStmt((j + 1) % size)
		g.stmts(1)
		g.depth--
		g.vars = vars
		g.line("}")
		g.stmts(1 + g.Intn(3))
		g.line("return")
		g.out.WriteString("}\n")
	}
}

// roundsOf does what together does, with two possible errors: it stops after a
// number of rounds, if that is not negative, and the others do not learn what the
// function hidden does, if that is not nil. It returns the number of rounds.
func (p *program) roundsOf(list []*ir.Func, most int, hidden *ir.Func) int {
	p.start(list)
	defer func() { p.drafts = nil }()
	if d := p.drafts[hidden]; d != nil {
		d.stale = false
	}
	n := 0
	for n != most && p.round(list) {
		n++
	}
	if p.drafts[hidden] != nil {
		p.results[hidden] = p.solve(hidden)
	}
	for _, fn := range slices.Backward(list) {
		if r := p.results[fn]; r != nil {
			p.order = append(p.order, r)
		}
	}
	return n
}

// TestGroupFaults checks that the tests notice if the analysis of functions that
// call each other ends too early, or overlooks one of them. Each kind of test looks
// for the error alone: at the plans as TestDifferential does, at the summaries as
// TestContract does, and at the outlines as TestOutlines does.
func TestGroupFaults(t *testing.T) {
	fns := load(t)
	rnd := rand.New(rand.NewSource(*randomSeed))
	rounds := make(map[int]int)
	faults := []struct {
		name  string
		wrong bool
		solve func(p *program, list []*ir.Func)
	}{
		{"nothing", false, func(p *program, list []*ir.Func) {
			if !p.together(list) {
				t.Errorf("%v: the summaries do not stay the same", list[0])
			}
		}},
		{"one round less", true, func(p *program, list []*ir.Func) {
			before := len(p.order)
			n := p.roundsOf(list, -1, nil)
			rounds[n]++
			p.order = p.order[:before]
			p.roundsOf(list, max(n-1, 1), nil)
		}},
		{"one function that seems to do nothing", true, func(p *program, list []*ir.Func) {
			p.roundsOf(list, -1, list[rnd.Intn(len(list))])
		}},
	}
	for _, fault := range faults {
		t.Run(fault.name, func(t *testing.T) {
			p := newProgram(fns)
			var members []*ir.Func
			ir.VisitFuncsBottomUp(fns, func(list []*ir.Func, recursive bool) {
				if recursive {
					fault.solve(p, list)
					members = append(members, list...)
					return
				}
				for _, fn := range slices.Backward(list) {
					p.function(fn)
				}
			})
			plans := plansOf(t, p)
			outlines := outlinesOf(plans)
			byPlan, bySummary, byOutline := 0, 0, 0
			for i, fn := range randomFunctions(members) {
				if testing.Short() {
					if byPlan != 0 && bySummary != 0 {
						break
					}
					if !fault.wrong && i%shortSample != 0 {
						continue
					}
				}
				one := []*ir.Func{fn}
				eachRun(one, func(r *run) bool {
					errs, diff := replay(r, plans, map[*ir.Func]*Graph{}, new(planStats))
					if len(errs) == 0 && diff == "" {
						return true
					}
					if byPlan++; byPlan == 1 {
						t.Logf("%v: %s %s", fn, strings.Join(errs, "; "), diff)
					}
					return false
				})
				problem := ""
				for seed := range int64(runsPerFunc) {
					watch(fn, seed, &watcher{after: func(in *interpreter, c *watched, results [][]pointer, panicked bool) {
						if r := p.results[c.fn]; problem == "" && r != nil && r.solved != nil && !c.opaque {
							problem = newHappening(in, c, results, panicked).breaks(&r.solved.effect)
						}
					}})
				}
				if problem != "" {
					if bySummary++; bySummary == 1 {
						t.Logf("%v: %s", fn, problem)
					}
				}
				eachWatch(one, outlines, new(outlineStats), func(_ *ir.Func, _ int64, problem string) {
					if byOutline++; byOutline == 1 {
						t.Logf("%v: %s", fn, problem)
					}
				})
			}
			t.Logf("%d functions: %d have a wrong plan, %d a wrong summary, %d a wrong outline", len(randomFunctions(members)), byPlan, bySummary, byOutline)
			if fault.wrong && (byPlan == 0 || bySummary == 0) {
				t.Error("fault not found")
			}
			if !fault.wrong && byPlan+bySummary+byOutline != 0 {
				t.Error("there is no fault to find")
			}
		})
	}
	t.Logf("groups by number of rounds: %v", rounds)
}
