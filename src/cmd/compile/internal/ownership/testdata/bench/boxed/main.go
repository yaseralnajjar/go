// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type operation interface {
	Apply(int) int
}

type pair struct{ x, y int }
type product [2]int

func (p pair) Apply(x int) int    { return p.x + p.y + x }
func (p product) Apply(x int) int { return p[0]*p[1] + x }

//go:noinline
func apply(i int) int {
	var op operation = pair{i, 1}
	if i&1 != 0 {
		op = product{i, 1}
	}
	return op.Apply(4)
}

func main() {
	const n = 1_000_000
	sum := 0
	for i := range n {
		sum += apply(i)
	}
	if sum == n*(n-1)/2+n/2+4*n {
		println("ok")
	}
}
