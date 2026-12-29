// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const length = 1 << 20

type node struct {
	next  *node
	value int
}

//go:noinline
func sum(n int) int {
	var head *node
	for i := range n {
		head = &node{next: head, value: i}
	}
	total := 0
	for head != nil {
		total += head.value
		head = head.next
	}
	return total
}

func main() {
	if sum(length) == length*(length-1)/2 {
		println("ok")
	}
}
