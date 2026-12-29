// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type node[T ~int] struct {
	next  *node[T]
	value *T
}

//go:noinline
func shift[T ~int](i T) T {
	p := &node[T]{value: new(i), next: &node[T]{value: new(i + 1)}}
	saved := new(node[T])
	saved, p, p.next, p.next = p, &node[T]{value: new(i + 2)}, &node[T]{value: new(i + 3)}, &node[T]{value: new(*p.next.value + 3)}
	return *saved.value + *p.value + *saved.next.value
}

func main() {
	const rounds = 1 << 18
	sum := 0
	for i := range rounds {
		sum += shift(i)
	}
	if sum == 3*rounds*(rounds-1)/2+6*rounds {
		println("ok")
	}
}
