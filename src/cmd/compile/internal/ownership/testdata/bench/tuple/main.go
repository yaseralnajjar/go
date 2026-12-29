// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func pair(i int) (int, int) {
	if i&15 == 0 {
		panic(1)
	}
	return i, i + 1
}

//go:noinline
func guarded(i int) (a, b int) {
	a, b = 1, 2
	defer func() {
		if recover() != nil {
			b++
		}
	}()
	return pair(i)
}

func main() {
	const count = 1 << 18
	var total int
	for i := range count {
		a, b := guarded(i)
		total += a + b
	}
	// Sum 2*i+1 on success. On each recovery add 4 instead.
	const failures = count / 16
	if total == count*count-16*failures*(failures-1)+3*failures {
		println("ok")
	}
}
