// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Ry_unwound recovers from panics in functions that it calls. It has the same
// variable twice: only for loads and stores of words, and with an address that a
// call gets.
package main

import (
	"progs/live"
	lib "progs/ry_lib"
)

type node = lib.Node

type pair struct {
	a, b *node
	n    int
}

func (p *pair) set(a, b *node) { p.a, p.b = a, b; p.n++ }

//go:noinline
func touch(p *pair) {}

//go:noinline
func words(i int) (n int) {
	defer func() { recover() }()
	var w pair
	w.set(lib.New(i), lib.New(i+1))
	n = lib.Panics(w.a, 1)
	return n + w.a.V + w.b.V
}

//go:noinline
func memory(i int) (n int) {
	defer func() { recover() }()
	var w pair
	touch(&w)
	w.set(lib.New(i), lib.New(i+1))
	n = lib.Panics(w.a, 1)
	return n + w.a.V + w.b.V
}

//go:noinline
func middle(i int) (n int) {
	var w pair
	w.set(lib.New(i), lib.New(i+1))
	n = lib.Panics(w.a, 1)
	return n + w.a.V + w.b.V
}

//go:noinline
func outer(i int) (n int) {
	defer func() { recover() }()
	return middle(i)
}

// lent has a loan of a claim when the callee panics.
//
//go:noinline
func lent(i int) (n int) {
	defer func() { recover() }()
	p := lib.First(lib.Chain(i, 2))
	n = lib.Panics(p, 1)
	return n + p.V
}

// merged has a phi of a loan and a claim.
//
//go:noinline
func merged(p *node, i int) (n int) {
	defer func() { recover() }()
	if i >= 0 {
		p = lib.New(i)
	}
	n = lib.Panics(p, 1)
	return n + p.V
}

var kept = lib.New(1)

func round(i int) {
	for name, f := range map[string]func(int) int{
		"words":  words,
		"memory": memory,
		"outer":  outer,
		"lent":   lent,
		"merged": func(i int) int { return merged(kept, i) + merged(kept, -1) },
	} {
		live.Check(f(i) == 0, name)
	}
	live.Check(kept.V == 1, "an object that others use")
}

func main() { live.Main("ry_unwound", round) }
