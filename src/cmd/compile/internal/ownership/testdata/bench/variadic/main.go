// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func fold(values ...int) int {
	n := 0
	for _, value := range values {
		n = 3*n + value
	}
	return n
}

func main() {
	sum := 0
	for i := range 1_000_000 {
		sum += fold(i&7, (i+1)&7, (i+2)&7, (i+3)&7)
	}
	// In each eight-call period every position takes each value 0..7.
	if sum == 140_000_000 {
		println("ok")
	}
}
