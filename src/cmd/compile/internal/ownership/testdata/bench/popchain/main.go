// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type entry struct{ serial, position, batch int }
type node struct {
	value *entry
	next  *node
}

func main() {
	const width = 256
	var head *node
	for batch := range 256 {
		for i := range width {
			p := &entry{batch*width + i, i, batch}
			head = &node{p, head}
		}
		for p := head; p != nil; p = p.next {
			p.value.position++
		}
		left := width
		for head != nil {
			old := head
			head = old.next
			if old.value.position != left || old.value.batch != batch {
				return
			}
			left--
			if old.value.serial != batch*width+left {
				return
			}
		}
		if left != 0 {
			return
		}
	}
	println("ok")
}
