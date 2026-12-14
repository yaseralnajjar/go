// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type node struct {
	index int
	value int
	next  *node
}

const count = 1 << 19

func main() {
	var head *node
	for i := range count {
		head = &node{index: i, value: i * 2, next: head}
	}
	for p := head; p != nil; p = p.next {
		p.value += p.index
	}
	sum := 0
	for p := head; p != nil; p = p.next {
		sum += p.value
	}
	if sum == 3*count*(count-1)/2 {
		println("ok")
	}
}
