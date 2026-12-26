// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type count int

//go:noinline
func keep(x count) *count { return new(x) }

//go:noinline
func acquire[T ~int](x T) *T {
	p := new(x)
	if x == 0 {
		panic(1)
	}
	return p
}

// The fast path replaces both slots. On either failure the caller
// reads the original values, even if the first acquisition succeeded.
func pair(x, y count) (result count) {
	p, q := keep(1), keep(2)
	defer func() {
		if recover() != nil {
			result = *p + *q
		}
	}()
	p, q = acquire(x), acquire(y)
	return *p + *q
}

func main() {
	for range 1 << 14 {
		if pair(40, 2) != 42 || pair(0, 2) != 3 || pair(40, 0) != 3 {
			return
		}
	}
	println("ok")
}
