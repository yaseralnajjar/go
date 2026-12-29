// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type node struct {
	next *node
	data *int
}

//go:noinline
func cell(x int) *int { return new(x) }

// Both new cells read the old generation. Keeping the child must
// release its parent without releasing the child's result.
func main() {
	const rounds = 1 << 16
	total := 0
	for i := range rounds {
		p := &node{data: cell(i), next: &node{data: cell(i + 1)}}
		p = &node{data: cell(*p.next.data + 1), next: &node{data: cell(*p.data + 3)}}
		total += *p.data
		p = p.next
		total += *p.data
	}
	if total == rounds*(rounds+4) {
		println("ok")
	}
}
