// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func cell(n int) *int {
	p := new(int)
	*p = n
	return p
}

//go:noinline
func add(a, b *int) int {
	return *a + *b
}

//go:noinline
func record(n int, sum *int) *int {
	p := new(int)
	*p = n
	*sum += *p
	return p
}

func main() {
	const rounds = 1 << 15
	sum := 0
	for i := range rounds {
		n := add(cell(i), cell(i+1))
		record(n, &sum)
	}
	if sum == rounds*rounds {
		println("ok")
	}
}
