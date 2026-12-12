// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func add64(x, y, carry uint64) (sum, carryOut uint64) {
	sum = x + y + carry
	// The sum will overflow if both top bits are set (x & y) or if one of them
	// is (x | y), and a carry from the lower place happened. If such a carry
	// happens, the top bit will be 1 + 0 + 1 = 0 (&^ sum).
	carryOut = ((x & y) | ((x | y) &^ sum)) >> 63
	return
}

func main() {
	x := uint64(17)
	var carry uint64
	for i := range 1000000 {
		x, carry = add64(x, 0x9e3779b97f4a7c15+uint64(i), carry)
	}
	if x == 18239216763171226722 && carry == 0 {
		println("ok")
	}
}
