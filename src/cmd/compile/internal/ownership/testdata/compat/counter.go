// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "golang.org/x/exp/constraints"

func count[T constraints.Integer](out chan<- int, n T) {
	total := 0
	for i := T(0); i < n; i++ {
		total++
	}
	out <- total
}
func main() {
	c := make(chan int)
	go count(c, uint8(255))
	go count(c, int16(1024))
	n := <-c + <-c
	if n == 1279 {
		println("ok")
	}
}
