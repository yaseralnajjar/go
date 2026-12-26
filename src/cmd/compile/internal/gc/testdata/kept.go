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

func main() {
	chosen(7)
	println("chosen", kept.x, kept.y)
	bits := chosenUnsafe(8)
	println("chosenUnsafe", kept.x, kept.y, bits)
}
