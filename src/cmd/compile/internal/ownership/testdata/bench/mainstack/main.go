// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const slots = 512

//go:noinline
func replace(a *[slots]uint32, i int) uint64 {
	k := i & (slots - 1)
	old := a[k]
	a[k] = uint32(i + 1)
	return uint64(old)
}

//go:noinline
func run(n int) uint64 {
	var a [slots]uint32
	var sum uint64
	for i := range n {
		sum += replace(&a, i)
	}
	return sum
}

func main() {
	const n = 1_000_000
	// Each value from 1 through n-slots is read once when replaced.
	if run(n) == (n-slots)*(n-slots+1)/2 {
		println("ok")
	}
}
