// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type record struct {
	child *record
	data  *int
}

//go:noinline
func cell(i int) *int {
	p := new(int)
	*p = i
	return p
}

func verify(p *int, want int) {
	if *p != want {
		println("bad")
	}
}

// Each combination of deferred readers occurs once per four calls.
// A new allocation after removal exercises immediate address reuse.
func retire(i int) int {
	p := &record{child: &record{data: cell(3*i + 1)}}
	m := make(map[int]*int)
	m[0] = cell(3*i + 2)
	if i&1 != 0 {
		defer verify(p.child.data, 3*i+1)
	}
	if i&2 != 0 {
		defer verify(m[0], 3*i+2)
	}
	p.child = new(record)
	delete(m, 0)
	p.data = cell(3*i + 3)
	return *p.data
}

func main() {
	const n = 1 << 17
	sum := 0
	for i := range n {
		sum += retire(i)
	}
	if sum == 3*n*(n+1)/2 {
		println("ok")
	}
}
