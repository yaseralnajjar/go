// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Arrays checks values that are passed and returned in memory instead of
// registers, and copies of structs and arrays with pointers.
package main

import "progs/live"

type item struct{ v int }

type large struct {
	a    [4]*item
	name string
	list []*item
	any  any
}

var (
	pair  [2]*item
	saved large
)

//go:noinline
func newItem(v int) *item { return &item{v} }

// clearPair gets the array in memory, while it overwrites the variable that the
// argument came from.
//
//go:noinline
func clearPair(a [2]*item) int {
	pair = [2]*item{}
	live.Churn()
	return a[0].v + a[1].v
}

// changeArgument overwrites a part of its own copy, whose pointers are only
// borrowed.
//
//go:noinline
func changeArgument(a [2]*item, l large) int {
	a[0] = nil
	a[1] = newItem(5)
	l.a[2] = nil
	l.list = nil
	live.Churn()
	return a[1].v + l.a[3].v
}

// addressTaken has an argument that arrives in registers and lives in memory.
//
//go:noinline
func addressTaken(p *item, change func(**item)) int {
	change(&p)
	live.Churn()
	return p.v
}

//go:noinline
func newLarge(v int) large {
	return large{
		a:    [4]*item{newItem(v), newItem(v + 1), newItem(v + 2), newItem(v + 3)},
		name: string(make([]byte, 40)),
		list: []*item{newItem(v)},
		any:  newItem(v),
	}
}

//go:noinline
func several(v int) (*item, large, [3]*item, error) {
	return newItem(v), newLarge(v), [3]*item{2: newItem(v)}, nil
}

func (l *large) sum() int {
	return l.a[0].v + l.a[3].v + len(l.name) + l.list[0].v + l.any.(*item).v
}

func round(i int) {
	pair = [2]*item{newItem(i), newItem(1)}
	live.Check(clearPair(pair) == i+1, "array as an argument")

	pair = [2]*item{newItem(i), newItem(1)}
	l := newLarge(i)
	live.Check(changeArgument(pair, l) == 5+i+3, "callee changes its copy")
	live.Churn()
	live.Check(pair[0].v == i && pair[1].v == 1 && l.sum() == 4*i+43, "the caller's copy")

	p := newItem(i)
	live.Check(addressTaken(p, func(q **item) { *q = newItem(9) }) == 9, "address of an argument")
	live.Churn()
	live.Check(p.v == i, "argument of the caller")

	// Copies share what they refer to, and end one after the other.
	saved = l
	l = large{}
	live.Churn()
	live.Check(saved.sum() == 4*i+43, "copy of a struct")
	two := [2]large{saved, newLarge(i + 1)}
	saved = two[1]
	two[0], two[1] = two[1], two[0]
	live.Churn()
	live.Check(two[1].sum() == 4*i+43 && two[0].sum() == saved.sum(), "swap in an array")
	saved = large{}
	pair = [2]*item{}

	a, b, c, err := several(i)
	live.Churn()
	live.Check(a.v == i && b.sum() == 4*i+43 && c[2].v == i && err == nil, "several results")

	// Results that nobody uses.
	newItem(i)
	newLarge(i)
	several(i)
	_, _, c, _ = several(i)
	live.Check(c[2].v == i, "one of several results")

	// A variable in memory that is new in each round of a loop.
	sum := 0
	for j := range 5 {
		var x [2]*item
		if j%2 == 0 {
			x[0] = newItem(j)
		}
		q := &x[j%2]
		if *q != nil {
			sum += (*q).v
		}
		x[1] = newItem(j)
		sum += x[(j|1)%2].v
	}
	live.Check(sum == 0+2+4+0+1+2+3+4, "variable of a loop")
}

func main() { live.Main("arrays", round) }
