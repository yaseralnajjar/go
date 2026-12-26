// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type node[T ~int] struct {
	next  *node[T]
	key   T
	value *T
}

//go:noinline
func detach[T ~int](x T) T {
	head := &node[T]{key: x, next: &node[T]{value: new(T)}}
	*head.next.value = x + 1
	next := head.next
	head.next = &node[T]{key: x + 2}
	var roots [2]*node[T]
	roots[0] = head
	roots[1] = next
	return roots[0].key + roots[0].next.key + *roots[1].value
}

func main() {
	const n = 1_000_000
	sum := 0
	for i := range n {
		sum += detach(i)
	}
	if sum == 3*n*(n+1)/2 {
		println("ok")
	}
}
