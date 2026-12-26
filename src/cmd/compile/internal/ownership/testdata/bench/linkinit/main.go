// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const base = 1 << 52
const count = 1 << 13

type node struct {
	value *int
	next  *node
}

// Start with an initialized suffix, extend the chain through several
// growth boundaries, then detach and consume each payload once.
func consume(start int) bool {
	head := &node{new(start + 2), &node{new(start + 1), &node{new(start), nil}}}
	for i := range 5 {
		head = &node{new(start + 3 + i), head}
	}
	n := 8
	for head != nil {
		old := head
		head = old.next
		n--
		if *old.value != start+n {
			return false
		}
	}
	return n == 0
}

func main() {
	for i := range count {
		if !consume(base + 8*i) {
			return
		}
	}
	println("ok")
}
