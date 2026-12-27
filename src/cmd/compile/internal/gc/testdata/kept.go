// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This program prints storage after the function that allocated it has
// returned. A release of it would be wrong.
package main

import "unsafe"

type point struct{ x, y int }

func newPoint(n int) *point { return &point{n, n + 1} }

var kept *point

func keep(p *point) { kept = p }

func ignore(p *point) {}

func choose(n int) func(*point) {
	if n > 0 {
		return keep
	}
	return ignore
}

func chosen(n int) {
	p := newPoint(n)
	choose(n)(p)
}

// The conversion makes a difference: the analysis of a function that uses
// package unsafe is less precise.
func chosenUnsafe(n int) uint64 {
	f := float64(n)
	p := newPoint(n)
	choose(n)(p)
	return *(*uint64)(unsafe.Pointer(&f))
}

func one(yield func(int) bool) { yield(1) }

func fail(p *point) {
	if p.x > 0 {
		panic("fail")
	}
}

// The function returns the first point, because a deferred call stops the
// panic. The defer statement is in the body of a range over a function.
func recovered(n int) (r *point) {
	for range one {
		defer func() { recover() }()
	}
	p := newPoint(n)
	r = p
	p.y++ // p is still the owner
	p = newPoint(n + 10)
	fail(p)
	r = p
	return r
}

var ints []int64

// The same, but what fails is an allocation of a constant size.
func tooLarge(n int) (r *point) {
	defer func() { recover() }()
	p := newPoint(n)
	r = p
	p.y++
	p = nil
	ints = make([]int64, 1<<60)
	r = nil
	return r
}

func main() {
	chosen(7)
	println("chosen", kept.x, kept.y)
	bits := chosenUnsafe(8)
	println("chosenUnsafe", kept.x, kept.y, bits)
	p := recovered(9)
	println("recovered", p.x, p.y)
	p = tooLarge(10)
	println("tooLarge", p.x, p.y)
}
