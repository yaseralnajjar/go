// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type node struct {
	next  *node
	value *int
}

//go:noinline
func shift(i int) int {
	p := &node{value: new(i), next: &node{value: new(i + 1)}}
	q := &node{value: new(i + 2), next: &node{value: new(i + 3)}}
	r := &node{value: new(i + 4)}
	old := &node{value: new(i + 5)}
	old, p, p.next = p, q, r
	return *old.value + *old.next.value + *p.value + *p.next.value
}

func main() {
	const rounds = 1 << 18
	sum := 0
	for i := range rounds {
		sum += shift(i)
	}
	if sum == rounds*(2*rounds+7) {
		println("ok")
	}
}
