// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// Keep the allocation across a call boundary in both modes.
//
//go:noinline
func cell(i int) *int {
	p := new(int)
	*p = i
	return p
}

func main() {
	const iterations = 1000000
	sum := 0
	for i := 0; i < iterations; i++ {
		p := cell(i)
		sum += *p
	}
	if sum == 499999500000 {
		println("ok")
	}
}
