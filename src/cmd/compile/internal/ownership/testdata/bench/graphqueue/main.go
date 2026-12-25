// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "container/list"

const rounds = 16384

// Reorder work before dispatch and drain the queue in priority order.
// Weight each item by its final position so that traversal order matters.
func dispatch(i int) int {
	q := list.New()
	a := q.PushBack(i)
	b := q.PushFront(i + 1)
	q.InsertBefore(6, a)
	q.MoveAfter(b, a)
	h := 0
	for e := q.Front(); e != nil; e = e.Next() {
		h = h*3 + e.Value.(int)
	}
	return h
}

func main() {
	total := 0
	for i := range rounds {
		total += dispatch(i)
	}
	if total == rounds*(2*rounds+53) {
		println("ok")
	}
}
