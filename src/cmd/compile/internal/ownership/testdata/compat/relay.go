// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "math/bits"

func rotate(in <-chan uint64, out chan<- uint64) {
	out <- bits.RotateLeft64(<-in, 4)
}
func main() {
	a := make(chan uint64)
	b := make(chan uint64)
	go rotate(a, b)
	a <- 1<<63 | 2
	n := 2 + <-b
	if n == 42 {
		println("ok")
	}
}
