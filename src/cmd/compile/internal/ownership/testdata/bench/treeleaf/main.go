// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type branch struct {
	left, right *branch
	value       *int
}

func pair(n int) *branch {
	return &branch{left: &branch{value: new(n)}, right: &branch{value: new(n)}}
}

// Only the left value survives this frame. Both allocations must be
// distinct while we read the right value and update the left one.
//
//go:noinline
func take(n int) *int {
	root := pair(n)
	*root.left.value++
	*root.left.value += *root.right.value
	return root.left.value
}

func main() {
	const count = 1 << 16
	total := 0
	for n := range count {
		p := take(n)
		total += *p
	}
	if total == count*count {
		println("ok")
	}
}
