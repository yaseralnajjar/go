// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// Subtraction requires unwinding the calls in order.
//
//go:noinline
func visit(n int) int {
	if n <= 0 {
		return 7
	}
	return n - visit(n-1)
}

func main() {
	const depth, passes = 4096, 256
	total := 0
	for range passes {
		total += visit(depth)
	}
	if total == (depth/2+7)*passes {
		println("ok")
	}
}
