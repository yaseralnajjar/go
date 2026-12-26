// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const workers = 128

// Keep both allocations live across the barrier. The receiver checks
// each pair independently of the order in which workers resume.
func arrange(i int, ready chan<- int, start <-chan int, results chan<- int) {
	values := []*int{new(2 * i), new(2*i + 1)}
	ready <- i
	<-start
	values[0], values[1] = values[1], values[0]
	results <- *values[0]<<8 | *values[1]
}

func main() {
	ready := make(chan int)
	start := make(chan int)
	results := make(chan int)
	for i := range workers {
		go arrange(i, ready, start, results)
	}
	var seen [workers]bool
	for range workers {
		i := <-ready
		if i < 0 || i >= workers || seen[i] {
			return
		}
		seen[i] = true
	}
	close(start)
	for range workers {
		v := <-results
		i := (v & 255) >> 1
		if v != (2*i+1)<<8|2*i || !seen[i] {
			return
		}
		seen[i] = false
	}
	println("ok")
}
