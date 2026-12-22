// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// A consumer learns its input size after a channel transfer. Keeping the
// input live through the computation also exercises cancellation cleanup.
type batch struct {
	count, seed int
}

func sum(n, seed int) int {
	for i := range n {
		seed += i
	}
	return seed
}

func worker(in <-chan *batch, out chan<- int) {
	job := <-in
	n := job.count
	total := sum(n, job.seed)
	out <- total + job.seed
}

func main() {
	const count = 16_000_000
	in := make(chan *batch, 4)
	out := make(chan int)
	for i := range 4 {
		j := new(batch)
		j.count = count
		j.seed = i
		in <- j
	}
	for range 4 {
		go worker(in, out)
	}
	result := 0
	for range 4 {
		x := <-out
		result += x
	}
	if result == 2*count*(count-1)+12 {
		println("ok")
	}
}
