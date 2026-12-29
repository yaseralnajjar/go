// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Closures that refer to variables in the heap, which refer back to the closures.
package main

import (
	"fmt"
	"sort"
	"strings"

	"progs/live"
)

var sink any

// escape makes sure that x is in the heap.
//
//go:noinline
func escape(x any) { sink = x; sink = nil }

func recursive(int) {
	var fib func(n int) int
	fib = func(n int) int {
		if n < 2 {
			return n
		}
		return fib(n-1) + fib(n-2)
	}
	escape(fib)
	live.Check(fib(10) == 55, "fib")
}

func memo(int) {
	seen := map[int]string{}
	var name func(n int) string
	name = func(n int) string {
		if s, ok := seen[n]; ok || n == 0 {
			return s
		}
		s := name(n/2) + fmt.Sprint(n%2)
		seen[n] = s
		return s
	}
	escape(name)
	live.Check(name(10) == "1010" && len(seen) == 4, "memo")
}

func mutual(int) {
	var even, odd func(n int) bool
	even = func(n int) bool { return n == 0 || odd(n-1) }
	odd = func(n int) bool { return n != 0 && even(n-1) }
	escape(even)
	escape(odd)
	live.Check(even(10) && !odd(10), "mutual")
}

// three has functions that refer to each other in a circle, and are set in another order.
func three(int) {
	var a, b, c func(n int) string
	c = func(n int) string { return "c" + a(n-1) }
	a = func(n int) string {
		if n <= 0 {
			return "a"
		}
		return "a" + b(n-1)
	}
	b = func(n int) string { return "b" + c(n-1) }
	escape(b)
	escape(c)
	escape(a)
	live.Check(a(6) == "abcabca", "three")
}

type box struct {
	name string
	f    func() string
	next *box
}

func inStruct(int) {
	var b box
	b.name = fmt.Sprint("box", 1)
	b.f = func() string { return b.name }
	escape(&b)
	live.Check(b.f() == "box1", "variable with a function")
}

func pointer(int) {
	b := &box{name: fmt.Sprint("box", 2)}
	b.f = func() string { return b.name }
	escape(b)
	live.Check(b.f() == "box2", "object with a function")
}

// reassigned captures the variable, not its value.
func reassigned(int) {
	var b *box
	f := func() string { return b.name }
	b = &box{name: fmt.Sprint("box", 3)}
	b.f = f
	escape(b)
	live.Check(b.f() == "box3", "variable with an object with a function")
	b.next = &box{name: fmt.Sprint("box", 4), f: f}
	b = b.next
	live.Check(b.f() == "box4", "variable with another object")
}

type shape interface{ text(depth int) string }

type shapeFunc func(depth int) string

func (f shapeFunc) text(depth int) string { return f(depth) }

type pair struct{ left, right shape }

func (p *pair) text(depth int) string {
	if depth == 0 {
		return "."
	}
	return "(" + p.left.text(depth-1) + p.right.text(depth-1) + ")"
}

func iface(int) {
	var s shape
	s = shapeFunc(func(depth int) string {
		if depth == 0 {
			return "x"
		}
		return "-" + s.text(depth-1)
	})
	escape(s)
	live.Check(s.text(3) == "---x", "interface variable")
}

func ifaces(int) {
	var s, t shape
	s = shapeFunc(func(depth int) string { return t.text(depth) })
	t = &pair{left: s, right: s}
	escape(s)
	live.Check(s.text(2) == "((..)(..))", "interface variables")
}

// kept returns a function that lives longer than the others.
func kept(i int) {
	f := newCounter(i)
	live.Churn()
	live.Check(f() == i+1 && f() == i+2, "kept")
}

func newCounter(n int) func() int {
	var next func() int
	next = func() int {
		if n++; n < 0 {
			return next()
		}
		return n
	}
	return next
}

// replaced has a variable whose functions refer to it, one after the other.
func replaced(i int) {
	var state func() string
	log := []string{}
	last := func() string { log = append(log, "last"); state = nil; return "last" }
	state = func() string {
		log = append(log, "first")
		state = func() string {
			log = append(log, "second")
			state = last
			return "second"
		}
		return "first"
	}
	escape(state)
	for state != nil {
		state()
	}
	live.Check(strings.Join(log, " ") == "first second last", "states")
}

// goroutines run functions that refer to a common one.
func goroutines(i int) {
	done := make(chan int)
	var walk func(lo, hi int) int
	walk = func(lo, hi int) int {
		if hi-lo < 2 {
			return lo
		}
		mid := (lo + hi) / 2
		c := make(chan int)
		go func() { c <- walk(lo, mid) }()
		return walk(mid, hi) + <-c
	}
	go func() { done <- walk(0, 16) }()
	live.Check(<-done == 120, "goroutines")
}

// list has functions in a slice, each of which refers to the slice.
func list(int) {
	var steps []func(k int) string
	for i := range 3 {
		steps = append(steps, func(k int) string {
			if k == 0 {
				return fmt.Sprint(i)
			}
			return fmt.Sprint(i) + steps[(i+1)%3](k-1)
		})
	}
	escape(steps[0])
	live.Check(steps[1](4) == "12012", "slice of functions")
}

func table(int) {
	ops := map[string]func(k int) string{}
	ops["a"] = func(k int) string { return "a" + ops["b"](k) }
	ops["b"] = func(k int) string {
		if k == 0 {
			return "b"
		}
		return "b" + ops["a"](k-1)
	}
	escape(ops)
	live.Check(ops["a"](1) == "abab", "map of functions")
}

type sorter struct {
	names []string
	less  func(i, j int) bool
}

func (s *sorter) Len() int           { return len(s.names) }
func (s *sorter) Less(i, j int) bool { return s.less(i, j) }
func (s *sorter) Swap(i, j int)      { s.names[i], s.names[j] = s.names[j], s.names[i] }

func method(int) {
	s := &sorter{names: strings.Fields("b c a")}
	s.less = func(i, j int) bool { return s.names[i] < s.names[j] }
	sort.Sort(s)
	live.Check(s.names[0] == "a" && s.names[2] == "c", "sorter")
	b := &box{}
	b.f = b.String // a method value
	live.Check(b.f() == "box ", "method value")
}

func (b *box) String() string { return "box " + b.name }

type large struct {
	a, b, c *box
	n       [12]int
}

// arguments passes a new object together with arguments that are in memory. The object
// becomes a member of a family before the first of them is stored.
func arguments(i int) {
	l := large{a: &box{name: fmt.Sprint("a", i)}, b: &box{name: fmt.Sprint("b", i)}, c: &box{name: "c"}}
	l.n[11] = i
	s := takes(l, &box{name: l.a.name, next: l.b}, l)
	l = large{}
	live.Churn()
	live.Check(s == fmt.Sprint("a", i, "b", i, "a", i, "b", i, "c", i), "arguments in memory")
}

//go:noinline
func takes(k large, b *box, l large) string {
	live.Churn()
	sink = b
	sink = nil
	return k.a.name + k.b.name + b.name + b.next.name + l.c.name + fmt.Sprint(l.n[11])
}

func main() {
	live.Main("recursive", recursive)
	live.Main("memo", memo)
	live.Main("mutual", mutual)
	live.Main("three", three)
	live.Main("struct", inStruct)
	live.Main("pointer", pointer)
	live.Main("reassigned", reassigned)
	live.Main("iface", iface)
	live.Main("ifaces", ifaces)
	live.Main("kept", kept)
	live.Main("replaced", replaced)
	live.Main("goroutines", goroutines)
	live.Main("method", method)
	live.Main("list", list)
	live.Main("table", table)
	live.Main("arguments", arguments)
}
