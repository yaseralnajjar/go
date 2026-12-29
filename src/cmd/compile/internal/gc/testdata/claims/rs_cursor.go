// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rs_cursor has objects that go along a chain which nobody else keeps. In each step, the
// field gets what the old object refers to, and gives up the old object.
package main

import (
	"fmt"
	"sync/atomic"
	_ "unsafe" // for linkname

	"progs/live"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

// A scope is in the family of the outermost one.
type scope struct {
	outer *scope
	id    int
	inv   int
}

// A resolver is a member because of its function, but not in the family of its scope.
type resolver struct {
	cur  *scope
	fail func(string)
	n    int
}

//go:noinline
func newScope(outer *scope, id int) *scope { return &scope{outer: outer, id: id, inv: ^id} }

func (r *resolver) open(id int) { r.cur = newScope(r.cur, id) }

func (r *resolver) close(id int) {
	live.Check(r.cur.id == id && r.cur.inv == ^id, "scope")
	r.cur = r.cur.outer
}

//go:noinline
func newResolver() *resolver {
	r := new(resolver)
	r.fail = func(string) { r.n++ }
	return r
}

func nested(depth int) {
	r := newResolver()
	for i := range depth {
		r.open(i)
	}
	for i := depth - 1; i >= 0; i-- {
		live.Churn()
		r.close(i)
	}
	live.Check(r.cur == nil, "end")
}

// The same with a pointer that is loaded and stored atomically.
type stack struct {
	top  atomic.Pointer[scope]
	fail func(string)
}

func swapped(depth int) {
	s := new(stack)
	s.fail = func(string) { s.top.Store(nil) }
	for i := range depth {
		s.top.Store(newScope(s.top.Load(), i))
	}
	for i := depth - 1; i >= 0; i-- {
		live.Churn()
		t := s.top.Load()
		live.Check(t.id == i && t.inv == ^i, "scope")
		live.Check(s.top.CompareAndSwap(t, t.outer), "CompareAndSwap")
	}
}

// Several fields change at once.
type pair struct{ a, b *scope }

type holder struct {
	pair
	fail func(string)
}

func pairs(depth int) {
	h := new(holder)
	h.fail = func(string) { h.pair = pair{} }
	for i := range depth {
		h.pair = pair{newScope(h.a, i), h.b}
		h.b = newScope(h.b, i)
	}
	for i := depth - 1; i >= 0; i-- {
		live.Churn()
		live.Check(h.a.inv == ^i && h.b.inv == ^i, "scopes")
		if i%2 == 0 {
			h.pair = pair{h.a.outer, h.b.outer}
		} else {
			h.pair = pair{h.b.outer, h.a.outer}
		}
	}
}

func main() {
	for _, depth := range []int{1, 2, 3, 4, 10, 100} {
		for _, f := range []func(int){nested, swapped, pairs} {
			f(depth)
		}
		if _, fault := check(); fault != "" {
			panic(fault)
		}
		fmt.Println("depth", depth, "ok")
	}
	fmt.Println("ok")
}
