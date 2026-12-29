// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Fa_scopes has an object that is at the end of several long chains, and moves along them,
// like go/parser when it resolves the names in functions that are nested deeply.
package main

import (
	"fmt"
	_ "unsafe" // for linkname

	"progs/live"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

type scope struct {
	outer   *scope
	objects map[string]*object
	depth   int
}

type object struct {
	name string
	decl any
	data any
}

type resolver struct {
	handle     *int
	fail       func(string)
	pkg, top   *scope
	unresolved []*object
	depth      int
	labels     *scope
	stack      [][]*object

	// Some objects refer to their scope. The runtime does not know such rings: when an object
	// is made, nothing says yet that it can be in one. So they stay, but must do no harm.
	rings bool
}

func newScope(outer *scope, depth int) *scope {
	return &scope{outer, make(map[string]*object, 4), depth}
}

func (r *resolver) open() {
	r.depth++
	r.top = newScope(r.top, r.depth)
}

func (r *resolver) close() {
	live.Check(r.top.depth == r.depth, "depth of the scope")
	r.depth--
	r.top = r.top.outer
}

func (r *resolver) openLabels() {
	r.labels = newScope(r.labels, r.depth)
	r.stack = append(r.stack, nil)
}

func (r *resolver) closeLabels() {
	live.Check(r.labels.depth == r.depth, "depth of the labels")
	r.stack = r.stack[:len(r.stack)-1]
	r.labels = r.labels.outer
}

func (r *resolver) declare(s *scope, name string) {
	o := &object{name: name, decl: r.handle}
	if r.rings && r.depth%3 == 0 {
		o.data = s // as a declaration of a package has
	}
	s.objects[name] = o
	r.unresolved = append(r.unresolved, o)
}

func (r *resolver) walk(depth int, verify func()) {
	if depth == 0 {
		return
	}
	r.open()
	defer r.close()
	r.declare(r.top, "x")
	r.openLabels()
	defer r.closeLabels()
	if depth%5 == 0 {
		r.declare(r.labels, "label")
	}
	verify()
	r.walk(depth-1, verify)
	verify()
}

func resolve(depth int, rings bool, verify func()) {
	r := &resolver{handle: new(int), rings: rings}
	r.fail = func(s string) { fmt.Println(r.depth, s) }
	r.pkg = newScope(nil, 1)
	r.top, r.depth = r.pkg, 1
	r.walk(depth, verify)
	live.Check(r.labels == nil && r.top == r.pkg && len(r.stack) == 0, "scopes at the end")
}

func main() {
	for _, depth := range []int{1, 2, 3, 5, 8, 20, 40, 70, 130, 300, 600} {
		n, every := 0, 1+depth/50
		for _, rings := range []bool{false, true} {
			resolve(depth, rings, func() {
				if n++; n%every == 0 {
					_, fault := check()
					live.Check(fault == "", fmt.Sprint(depth, ", step ", n, ": ", fault))
				}
			})
			live.Churn()
		}
	}
	nothing := func() {}
	for i := range 10 {
		resolve(1000, i%2 == 0, nothing)
		live.Churn()
	}
	live.Main("few", func(i int) { resolve(i%10, false, nothing) })
	live.Main("many", func(i int) { resolve(i%200, false, nothing) })
}
