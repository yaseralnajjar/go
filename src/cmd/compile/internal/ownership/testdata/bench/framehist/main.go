// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const batches = 8192
const width = 16

//go:noinline
func histogram() []int {
	return make([]int, 256)
}

// Count equal pairs per batch. Each iteration owns a new zeroed table
// across all input waits and the result handoff.
func count(in <-chan byte, out chan<- int) {
	for range batches {
		freq := histogram()
		pairs := 0
		for range width {
			b := <-in
			pairs += freq[b]
			freq[b]++
		}
		out <- pairs
	}
}

func main() {
	in := make(chan byte, 4)
	out := make(chan int)
	go count(in, out)
	for i := range batches {
		for j := range width {
			in <- byte(i + j%4)
		}
		// Four distinct values, each occurring four times.
		if <-out != 24 {
			return
		}
	}
	println("ok")
}
