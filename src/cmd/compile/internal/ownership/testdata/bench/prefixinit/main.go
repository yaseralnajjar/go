// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const base = 1 << 52

type node struct {
	data *int
	next *node
}

// The first replacement transfers the old list. The second drops it.
// A fresh head is constructed on every iteration.
func main() {
	for i := range 1 << 13 {
		v := base + 8*i
		h := &node{new(v), nil}
		h = &node{new(v + 2), &node{new(v + 1), h}}
		if h == nil || *h.data != v+2 {
			return
		}
		h = &node{new(v + 4), &node{new(v + 3), nil}}
		h = &node{new(v + 7), &node{new(v + 6), &node{new(v + 5), h}}}
		n := 8
		for h != nil {
			n--
			if *h.data != v+n {
				return
			}
			h = h.next
		}
		if n != 3 {
			return
		}
	}
	println("ok")
}
