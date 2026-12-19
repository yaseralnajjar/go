// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "example.org/listborrow/list"

const count = 1 << 18

// Follow a generic constructor across a package boundary. Modify each
// payload through a cursor, then verify every value before popping it.
func check[T ~uint64](base T) bool {
	var head *list.Node[T]
	for i := range count {
		head = list.Push(head, base+T(i))
	}
	for p := head; p != nil; p = p.Next {
		q := p
		q.Value ^= 0xa5a5
	}
	left := count
	for head != nil {
		p := head
		left--
		if p.Value != (base+T(left))^0xa5a5 {
			return false
		}
		head = head.Next
	}
	return left == 0
}

func main() {
	if check(uint64(1 << 48)) {
		println("ok")
	}
}
