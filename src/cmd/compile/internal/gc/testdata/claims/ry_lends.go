// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Ry_lends uses results that may be loans after their source has changed, and
// functions that look quiet.
package main

import (
	"strconv"
	"strings"

	"progs/live"
	lib "progs/ry_lib"
)

type node = lib.Node

func full(i int) *node {
	n := lib.Chain(i, 4)
	n.Other = lib.New(i + 10)
	n.Name = strings.Repeat("n", i%5+3)
	n.List = []*node{lib.New(i + 20), lib.New(i + 21), lib.New(i + 22)}
	n.Pair = [2]*node{lib.New(i + 30), lib.New(i + 31)}
	n.One = lib.One{lib.New(i + 40)}
	n.M = map[int]*node{1: lib.New(i + 50), 2: lib.New(i + 51)}
	n.Any = lib.New(i + 60)
	return n
}

func check(got, want int, what string) { live.Check(got == want, what+" "+strconv.Itoa(got)) }

//go:noinline
func many(i int) int {
	n := full(i)
	a, b, c, d, f, s, l, e, g := lib.Many(n)
	*n = node{V: n.V}
	n = nil
	live.Churn()
	return a.V + b.V + c.V + d.V + int(f) + len(s) + l[1].V + e.V + g.V
}

//go:noinline
func inMemory(i int) (sum int) {
	n := full(i)
	n.Next.Pair = [2]*node{lib.New(1), lib.New(2)}
	n.Next.Next.Next = lib.Chain(i, 3)
	for range 2 {
		p, arr, f, q := lib.InMemory(n)
		n = p
		live.Churn()
		sum += arr[0].V + arr[1].V + int(f) + q.V
	}
	return sum
}

//go:noinline
func floats(i int) int {
	x, p, y, q := lib.Floats(1, full(i), 2, full(i+1))
	live.Churn()
	return int(x) + p.V + int(y) + q.V
}

//go:noinline
func interfaces(i int) int {
	n := full(i)
	p := lib.AsNode(n.Any)
	n.Any = nil
	q := lib.AsNode(lib.Wrap(lib.New(i)))
	r := lib.AsNode(lib.WrapOne(lib.New(i)))
	g := lib.AsGetter(n)
	n.One.P = nil
	s := lib.AsNode(g)
	t := lib.AsNode(&n.Next)
	n.Next = nil
	live.Churn()
	return p.V + q.V + r.V + s.V + t.V + g.Get().V
}

//go:noinline
func slices(i int) int {
	n := full(i)
	l := lib.Tail(n.List)
	n.List = nil
	live.Churn()
	e := lib.Elem(l, 1)
	x := *e
	l = nil
	live.Churn()
	v := x.V + (*e).V
	*e = nil
	live.Churn()
	return v + x.V
}

//go:noinline
func slot(i int) int {
	p := lib.Slot(full(i))
	q := *p
	live.Churn()
	*p = lib.New(1)
	live.Churn()
	return q.V + (*p).V
}

//go:noinline
func texts(i int) string {
	s := lib.Trim("  " + strconv.Itoa(i*1000+1000))
	live.Churn()
	t := lib.Trim(s + strconv.Itoa(i+10))
	s = ""
	live.Churn()
	return t
}

//go:noinline
func maps(i int) int {
	n := full(i)
	p := lib.Lookup(n, 1)
	q, ok := lib.LookupTwo(n, 2)
	r, no := lib.LookupTwo(n, 3)
	lib.Delete(n.M, 1)
	n.M = nil
	live.Churn()
	live.Check(ok && !no && r == nil, "map")
	return p.V + q.V
}

//go:noinline
func values(i int) int {
	c := lib.Cur{lib.New(i), lib.New(i + 1)}
	p, q := c.Last(), c.Now()
	c = lib.Cur{}
	l := lib.Large{A: [3]*node{lib.New(1), lib.New(i), lib.New(2)}}
	r := l.At(1)
	l.A[1] = nil
	live.Churn()
	return p.V + q.V + r.V
}

//go:noinline
func ownFrames(i int) int {
	n := full(i)
	p, q := lib.Frame(n), lib.Temp(n)
	n.Next = nil
	live.Churn()
	return p.V + q.V
}

//go:noinline
func mixes(i int) int {
	n := full(i)
	p := lib.Mix(n, i%2 == 0)
	q := lib.Mix(n, i%2 != 0)
	n.Next = nil
	live.Churn()
	return p.V + q.V
}

//go:noinline
func picks(i int) int {
	a, b := full(i), full(i)
	p := lib.Pick(i%3, a, b, lib.Chain(i+1, 1))
	q := lib.Both(i%2, a, b)
	lib.Cut(a.Next)
	lib.Cut(b.Next)
	a, b = nil, nil
	live.Churn()
	return p.V + q.V
}

// pickLocal has arguments that rely on the frame, on a claim and on a parameter.
//
//go:noinline
func pickLocal(i int, n *node) int {
	var x node
	x.Next = lib.New(i + 1)
	p := lib.Pick(i%3, &x, n, lib.Chain(i+1, 1))
	x.Next = nil
	n.Next = nil
	live.Churn()
	return p.V
}

//go:noinline
func ends(i int) int {
	n := full(i)
	n.Next = lib.EndOf(n.Next)
	live.Churn()
	n = lib.Param(n, 1)
	live.Churn()
	return n.V
}

// frames stores results into the variable that they come from.
//
//go:noinline
func frames(i int) int {
	var x node
	x.Next = lib.Chain(i, 5)
	x.Next = lib.First(x.Next)
	live.Churn()
	x.Next, x.Other = lib.First(x.Next), x.Next
	live.Churn()
	x.Other.Next, x.Next = nil, lib.First(x.Next)
	live.Churn()
	x = node{Next: lib.First(&x)}
	live.Churn()
	return x.Next.V
}

//go:noinline
func recursion(i int) int {
	n := full(i)
	p := lib.Even(n, i%4)
	lib.CutAll(n)
	n = nil
	live.Churn()
	return p.V
}

// notQuiet has a loan of a slot that each of these functions ends.
//
//go:noinline
func notQuiet(i int) int {
	n := full(i)
	sum := 0
	p := n.List[0]
	lib.CopyInto(n.List, []*node{nil})
	live.Churn()
	sum += p.V
	p = n.List[1]
	lib.ClearList(n.List)
	live.Churn()
	sum += p.V
	n.List[0] = lib.New(5)
	p = n.List[0]
	lib.AppendInPlace(n.List, nil)
	live.Churn()
	sum += p.V
	p = n.M[1]
	lib.Delete(n.M, 1)
	live.Churn()
	sum += p.V
	p = n.Pair[0]
	lib.Assign(n, n.Next)
	live.Churn()
	sum += p.V
	p = n.Next
	lib.Either(n, n.Next, true)
	live.Churn()
	sum += p.V
	n = full(i)
	p = n.Next
	lib.ThroughNew(n)
	live.Churn()
	sum += p.V
	n.Next = lib.New(7)
	p = n.Next
	lib.Calls(func() { n.Next = nil })
	live.Churn()
	sum += p.V
	n.Next = lib.New(8)
	p = n.Next
	lib.Unsafely(n)
	live.Churn()
	return sum + p.V
}

// quiet has loans over functions that end none, and drops what they rely on after.
//
//go:noinline
func quiet(i int) int {
	n := full(i)
	p := n.Next
	a := lib.Sum(n)
	q := p.Next
	n = nil
	a += lib.Sum(q) + int(lib.Loaded(q))
	q = lib.First(q)
	a += lib.Sum(q)
	return a
}

//go:noinline
func generics(i int) int {
	x, y := i, i+1
	b := lib.Boxes(&x, &y)
	p := lib.Second(b)
	c := lib.Boxes(lib.New(i), lib.New(i+1))
	q := lib.Second(c)
	c.Next = nil
	b.Next = nil
	r := lib.Choose(i%2 == 0, lib.New(i), lib.New(i))
	s := lib.Choose(i%2 == 0, strconv.Itoa(i+100), strconv.Itoa(i+101))
	t := lib.Choose[any](i%2 == 0, lib.New(i), lib.New(i))
	u := lib.Choose(i%2 == 0, []*node{lib.New(i)}, []*node{lib.New(i)})
	live.Churn()
	k, _ := strconv.Atoi(s)
	return *p + q.V + r.V + k - 100 - i%2 + t.(*node).V + u[0].V
}

//go:noinline
func wrappers(i int) int {
	e := &lib.Embeds{Node: full(i)}
	var g lib.Getter = e
	p := g.Get()
	get := e.Get
	q := get()
	f := (*lib.Embeds).Get
	r := f(e)
	s := lib.Getter.Get(*e)
	e.Node.Next = nil
	live.Churn()
	return p.V + q.V + r.V + s.V
}

// closures are called directly and by others.
//
//go:noinline
func closures(i int) int {
	n := full(i)
	next := func(m *node) *node { return m.Next }
	captured := func() *node { return n.Next }
	p, q := next(n), captured()
	n.F = captured
	r := n.F()
	n.F = nil
	n.Next = nil
	live.Churn()
	return p.V + q.V + r.V
}

func nodes(n *node) func(func(int, *node) bool) {
	return func(yield func(int, *node) bool) {
		for i := 0; n != nil; i++ {
			m := n
			n = lib.First(n)
			if !yield(i, m) {
				return
			}
		}
	}
}

//go:noinline
func ranges(i int) int {
	var last *node
	sum := 0
	for k, n := range nodes(lib.Chain(i, 5)) {
		if k == 3 {
			break
		}
		if last != nil {
			lib.Cut(last)
		}
		live.Churn()
		sum += n.V
		last = n
	}
	live.Churn()
	return sum + last.V
}

//go:noinline
func names(i int) {
	n := full(i)
	var s [3]string
	p := lib.ViaInlined(n, &s)
	live.Check(s == [3]string{"progs/ry_lib.Named", "progs/ry_lib.inlined", "progs/ry_lib.ViaInlined"}, s[0]+" "+s[1]+" "+s[2])
	n.Next = nil
	live.Churn()
	check(p.V, i+2, "named")
}

func round(i int) {
	check(many(i), i*8+1+2+10+30+31+21+i%5+3, "many")
	check(inMemory(i), 6*i+67, "in memory")
	check(floats(i), 2*i+7, "floats")
	lib.Top = lib.New(3)
	check(interfaces(i), 6*i+141, "interfaces")
	lib.Top = nil
	check(slices(i), 3*(i+22), "slices")
	check(slot(i), i+2, "slot")
	live.Check(texts(i) == strconv.Itoa(i*1000+1000)+strconv.Itoa(i+10), "texts")
	check(maps(i), 2*i+101, "maps")
	check(values(i), 3*i+1, "values")
	check(ownFrames(i), 2*i+2, "own frames")
	check(mixes(i), 2*i+1, "mixes")
	check(picks(i), 2*i+3, "picks")
	check(pickLocal(i, lib.Chain(i, 2)), i+1, "pick local")
	check(ends(i), i+3, "ends")
	check(frames(i), i+3, "frames")
	check(recursion(i), i+i%4, "recursion")
	check(notQuiet(i), (i+20)+(i+21)+5+(i+50)+(i+30)+(i+1)+(i+1)+7+8, "not quiet")
	check(quiet(i), 4*i+6+2*i+5+i+3, "quiet")
	check(generics(i), 6*i+2, "generics")
	check(wrappers(i), 4*i+4, "wrappers")
	check(closures(i), 3*i+3, "closures")
	check(ranges(i), 3*i+3+i+2, "ranges")
	names(i)
	check(lib.Used(), 9, "used")
}

func main() { live.Main("ry_lends", round) }
