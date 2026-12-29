// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type batch struct {
	items [4]*int
}

//go:noinline
func cell(x int) *int {
	p := new(int)
	*p = x
	return p
}

//go:noinline
func sum(i int) int {
	b := batch{items: [4]*int{3: cell(i)}}
	if i&1 == 0 {
		b.items[0] = cell(i + 1)
	} else {
		b.items[0] = cell(i - 1)
	}
	return *b.items[3] + *b.items[0]
}

func main() {
	const n = 100_000
	total := 0
	for i := range n {
		total += sum(i)
	}
	if total == n*(n-1) {
		println("ok")
	}
}
