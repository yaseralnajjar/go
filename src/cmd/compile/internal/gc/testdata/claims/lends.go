// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Lends calls functions that lend their results, and ends the loans in each way
// that there is while it still uses the results.
package main

import (
	"strconv"
	"strings"

	"progs/lender"
	"progs/live"
)

type node = lender.Node

//go:noinline
func afterStore(i int) int {
	n := lender.Chain(i, 3)
	p, q := lender.First(n), lender.Second(n)
	n.Next = nil
	live.Churn()
	return p.V + q.V + n.V
}

//go:noinline
func afterCall(i int) int {
	n := lender.Chain(i, 3)
	p := lender.First(n)
	lender.Clear(n)
	live.Churn()
	return p.V
}

//go:noinline
func ofTemporary(i int) int {
	p := lender.First(lender.Chain(i, 3))
	live.Churn()
	return p.V
}

//go:noinline
func ofFrame(i int) (*node, int) {
	var n, m node
	n.Next = lender.New(i)
	m.Next = lender.New(i + 1)
	p, q := lender.First(&n), lender.First(&m)
	n.Next = lender.New(-1)
	live.Churn()
	v := p.V
	return q, v // m is gone then
}

//go:noinline
func ofLoopVariable(i int) (last *node) {
	for j := range 3 {
		var n node
		n.Next = lender.New(i + j)
		p := lender.First(&n)
		if last != nil {
			live.Check(last.V == i+j-1, "node of the variable before")
		}
		last = p
		live.Churn()
	}
	return last
}

//go:noinline
func ofGlobal(i int) int {
	lender.Top = lender.Chain(i, 2)
	p, q := lender.Global(), lender.Switch(lender.Top, 8)
	lender.Top = nil
	live.Churn()
	return p.V + q.V
}

//go:noinline
func ofTwo(i int) int {
	p := lender.Pick(i%2 == 0, lender.Chain(i, 2), lender.Chain(i+1, 1))
	q := lender.Pick(i%2 != 0, lender.Chain(i, 2), lender.Chain(i+1, 1))
	live.Churn()
	return p.V + q.V
}

//go:noinline
func fields(i int) int {
	n := lender.New(i)
	n.Any = lender.New(i)
	n.Name = strings.Repeat("x", i%7+1)
	n.List = []*node{lender.New(1), lender.New(i)}
	a, s, l := lender.Fields(n)
	*n = node{}
	live.Churn()
	return a.(*node).V + len(strings.Trim(s, "x")) + len(s) + l[0].V + l[1].V
}

//go:noinline
func mixed(i int) int {
	n := lender.Chain(i, 2)
	p, q := lender.Mixed(n)
	_, _ = lender.Mixed(n)
	n = nil
	live.Churn()
	return p.V + q.V
}

// walk gives up each node of the list as soon as it has the next one.
//
//go:noinline
func walk(i int) (sum int) {
	n := lender.Chain(i, 4)
	for n != nil {
		sum += n.V
		n = lender.First(n)
		live.Churn()
	}
	return sum
}

//go:noinline
func swapping(i int) int {
	p, q := lender.Chain(i, 5), lender.Chain(i+10, 5)
	for range 3 {
		p, q = lender.First(q), lender.Same(p)
		live.Churn()
	}
	return p.V + q.V
}

//go:noinline
func otherGoroutine(i int) int {
	n := lender.Chain(i, 2)
	p := lender.Locked(n)
	q := lender.First(n)
	done := make(chan bool)
	go func() {
		lender.Clear(n)
		live.Churn()
		done <- true
	}()
	<-done
	return p.V + q.V
}

//go:noinline
func atomics(i int) int {
	n := lender.New(i)
	n.SetAtomic(lender.New(i))
	p := n.Atomic()
	n.SetAtomic(nil)
	live.Churn()
	return p.V
}

//go:noinline
func looksLent(i int) int {
	n := lender.Chain(i, 3)
	p := lender.OwnTable(nil, i)
	table := make([]*node, 2)
	q := lender.OwnTable(table, i)
	table[0] = nil
	r := lender.Take(n)
	last := lender.Last(r)
	r.Next = nil
	live.Churn()
	return p.V + q.V + r.V + last.V
}

//go:noinline
func cases(i int) int {
	n := lender.Chain(i, 4)
	n.Kids = [2]*node{lender.New(i), lender.New(i)}
	n.Next.Kids = n.Kids
	lender.Top = n.Next
	p := lender.Switch(n, i%9)
	*n = node{V: n.V}
	lender.Top = nil
	live.Churn()
	return p.V
}

//go:noinline
func unknownCallee(g lender.Getter, f func(*node) *node, n *node) (*node, *node) {
	return g.Get(), f(n)
}

//go:noinline
func values(i int) int {
	n := lender.Chain(i, 2)
	p, q := unknownCallee(n, lender.First, n)
	get := n.Get
	r := get()
	defer lender.First(n) // discards the result
	go lender.First(lender.Chain(i, 2))
	var g lender.Getter = n
	s := g.Get() // the compiler finds the function
	n.Next = nil
	live.Churn()
	return p.V + q.V + r.V + s.V
}

//go:noinline
func generic(i int) int {
	b := lender.NewBox(node{V: i})
	c := lender.NewBox(strconv.Itoa(i))
	p, q := b.Get(), c.Get()
	r := lender.Apply(b, lender.Same)
	*b, *c = *lender.NewBox(node{V: -1}), *lender.NewBox("")
	live.Churn()
	v, _ := strconv.Atoi(*q)
	return p.V + v + r.V
}

//go:noinline
func failing(n *node) (v int) {
	defer func() {
		recover()
		live.Churn()
		v = n.Next.V
	}()
	p := lender.First(n)
	return lender.Switch(p, 10).V
}

// quiet uses loans while functions run that do not end them.
//
//go:noinline
func quiet(n *node) int {
	p := n.Next
	a := lender.Sum(n)
	q := p.Next
	b := lender.Rebuild(n)
	return a - b + p.V + q.V
}

//go:noinline
func names(i int) {
	n := lender.Chain(i, 3)
	var name string
	p := lender.Caller(n, &name)
	live.Check(name == "main.names" && p.V == i+1, name)
	p = lender.Named(n, &name)
	live.Check(name == "progs/lender.Named" && p.V == i+2, name)
}

func round(i int) {
	check := func(got, want int, what string) { live.Check(got == want, what) }
	check(afterStore(i), 3*i+3, "after a store")
	check(afterCall(i), i+1, "after a call")
	check(ofTemporary(i), i+1, "loan of a temporary object")
	q, v := ofFrame(i)
	live.Churn()
	check(q.V+v, 2*i+1, "loan of a variable")
	check(ofLoopVariable(i).V, i+2, "loan of a variable of a loop")
	check(ofGlobal(i), 2*i+1, "loan of a global")
	check(ofTwo(i), 2*i+2, "loan of one of two")
	check(fields(i), 2*i+1+i%7+1, "fields")
	check(mixed(i), 2*i+2, "loan and claim")
	check(walk(i), 4*i+6, "walk")
	check(swapping(i), 2*i+13, "swapping")
	check(otherGoroutine(i), 2*i+2, "goroutine")
	check(atomics(i), i, "atomic pointer")
	check(looksLent(i), 4*i+3, "results that are claims")
	check(cases(i), i+[9]int{0, 1, 2, 0, 0, 0, 0, 3, 1}[i%9], "switch")
	check(values(i), 4*i+4, "unknown callees")
	check(generic(i), 3*i, "generic functions")
	check(failing(lender.Chain(i, 2)), i+1, "panic")
	check(quiet(lender.Chain(i, 3)), 2*i+3, "quiet functions")
	names(i)
}

func main() { live.Main("lends", round) }
