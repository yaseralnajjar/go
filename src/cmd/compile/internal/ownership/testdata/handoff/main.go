// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "example.org/handoff/leaf"

func next(seed *int) int {
	*seed++
	println("evaluated")
	return *seed
}

func main() {
	c := make(chan int)
	seed := 0
	go leaf.Worker(c, next(&seed), next(&seed))
	seed = 42
	println("parent starts")
	first := <-c
	println("first receive returned")
	second := <-c
	if seed == 42 && first == 1 && second == 2 {
		println("pass")
	}
}
