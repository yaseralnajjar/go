// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func add(p *int64, n int64) { *p += n }

//go:noinline
func twice(p *int64) { *p *= 2 }

//go:noinline
func finish(n int64) (r int64) {
	defer add(&r, 3)
	if n&1 == 0 {
		defer twice(&r)
	}
	return n
}

func main() {
	var sum int64
	for n := int64(0); n < 1_000_000; n++ {
		sum += finish(n)
	}
	// Consecutive inputs 2*i and 2*i+1 contribute 6*i+7.
	if sum == 750_002_000_000 {
		println("ok")
	}
}
