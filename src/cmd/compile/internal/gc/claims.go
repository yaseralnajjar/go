// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gc

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/pgoir"
	"cmd/compile/internal/ssa"
	"cmd/compile/internal/ssagen"
	"cmd/compile/internal/types"
	"cmd/internal/obj"
	"slices"
	"strings"
	"sync"
)

// compileCalleesFirst is compileFunctions for a package that counts claims. It
// compiles a function after those that it calls, so that the backend knows what
// they do to the claims of their caller. Functions that call each other do not
// know that of each other. So the code does not depend on the number of workers.
func compileCalleesFirst(profile *pgoir.Profile) {
	groups, callees := groupCalls(compilequeue)
	compilequeue = nil
	ssa.SetClaimCallees(callees)

	var mu sync.Mutex
	wake := sync.NewCond(&mu)
	left := len(groups)
	var ready []*callGroup
	for _, g := range groups {
		if g.waits == 0 {
			ready = append(ready, g)
		}
		base.Ctxt.DwTextCount += len(g.funcs) // at most
	}
	first := len(base.Ctxt.Text) // of the second forms, which come in any order

	types.CalcSizeDisabled = true // not safe to calculate sizes concurrently
	base.Ctxt.InParallel = true

	var wg sync.WaitGroup
	for workerId := range base.Flag.LowerC {
		// TODO: replace with wg.Go when the oldest bootstrap has it.
		wg.Add(1)
		go func() {
			defer wg.Done()
			mu.Lock()
			defer mu.Unlock()
			for {
				for len(ready) == 0 && left > 0 {
					wake.Wait()
				}
				if left == 0 {
					return
				}
				g := ready[len(ready)-1]
				ready = ready[:len(ready)-1]
				mu.Unlock()
				for _, fn := range g.funcs {
					vars, relocs := slices.Clone(fn.Dcl), slices.Clone(fn.LSym.R)
					ssagen.Compile(fn, workerId, profile)
					sym := ssa.LentSym(fn.LSym)
					if sym == nil {
						continue
					}
					// Once more, in the form that lends its results.
					own := fn.LSym
					mu.Lock()
					fn.InitSecondLSym(sym)
					mu.Unlock()
					fn.Dcl, fn.LSym.R = vars, relocs
					ssagen.Compile(fn, workerId, profile)
					fn.LSym = own
				}
				mu.Lock()
				left--
				for _, user := range g.users {
					user.waits--
					if user.waits == 0 {
						ready = append(ready, user)
					}
				}
				wake.Broadcast()
			}
		}()
	}
	wg.Wait()
	slices.SortFunc(base.Ctxt.Text[first:], func(a, b *obj.LSym) int { return strings.Compare(a.Name, b.Name) })

	base.Ctxt.InParallel = false
	types.CalcSizeDisabled = false
}

// A callGroup is a function, or some that call each other.
type callGroup struct {
	funcs []*ir.Func
	users []*callGroup // that call one of funcs
	waits int          // number of groups that have to be compiled before
}

// groupCalls divides funcs and the closures in them into groups. A closure
// counts as a caller of the function that has it, since it has to be compiled
// after that. For each function groupCalls also returns the callees that are not in
// its group.
func groupCalls(funcs []*ir.Func) (groups []*callGroup, callees map[*ir.Func][]*obj.LSym) {
	type node struct {
		num, low int // as in Tarjan's algorithm
		calls    []*ir.Func
		group    *callGroup
	}
	callees = make(map[*ir.Func][]*obj.LSym)
	nodes := make(map[*ir.Func]*node)
	var add func(fn *ir.Func)
	add = func(fn *ir.Func) {
		nodes[fn] = new(node)
		for _, closure := range fn.Closures {
			add(closure)
			nodes[closure].calls = append(nodes[closure].calls, fn)
		}
	}
	for _, fn := range funcs {
		add(fn)
	}

	var stack []*ir.Func
	num := 0
	var visit func(fn *ir.Func) *node
	visit = func(fn *ir.Func) *node {
		n := nodes[fn]
		num++
		n.num, n.low = num, num
		stack = append(stack, fn)
		ir.VisitList(fn.Body, func(x ir.Node) {
			if x.Op() != ir.OCALLFUNC {
				return
			}
			name, ok := x.(*ir.CallExpr).Fun.(*ir.Name)
			switch {
			case !ok || name.Class != ir.PFUNC || name.Func == nil:
			case nodes[name.Func] != nil:
				n.calls = append(n.calls, name.Func)
			case name.Func.LSym != nil:
				callees[fn] = append(callees[fn], name.Func.LSym) // compiled earlier, if at all
			}
		})
		for _, callee := range n.calls {
			switch m := nodes[callee]; {
			case m.num == 0:
				n.low = min(n.low, visit(callee).low)
			case m.group == nil:
				n.low = min(n.low, m.num)
			}
		}
		if n.low < n.num {
			return n
		}
		g := new(callGroup)
		groups = append(groups, g)
		for {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			nodes[top].group = g
			g.funcs = append(g.funcs, top)
			if top == fn {
				break
			}
		}
		// A function was pushed before the closures in it, or they are not in
		// one group.
		for i, j := 0, len(g.funcs)-1; i < j; i, j = i+1, j-1 {
			g.funcs[i], g.funcs[j] = g.funcs[j], g.funcs[i]
		}
		seen := map[*callGroup]bool{g: true}
		for _, member := range g.funcs {
			for _, callee := range nodes[member].calls {
				h := nodes[callee].group
				if h != g {
					callees[member] = append(callees[member], callee.LSym)
				}
				if !seen[h] {
					seen[h] = true
					h.users = append(h.users, g)
					g.waits++
				}
			}
		}
		return n
	}
	var visitAll func(fn *ir.Func)
	visitAll = func(fn *ir.Func) {
		if nodes[fn].num == 0 {
			visit(fn)
		}
		for _, closure := range fn.Closures {
			visitAll(closure)
		}
	}
	for _, fn := range funcs {
		visitAll(fn)
	}
	return groups, callees
}
