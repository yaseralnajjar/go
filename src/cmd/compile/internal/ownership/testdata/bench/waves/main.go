// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func mix(n uint64) uint64 {
	for i := range 1 << 21 {
		n = (n ^ uint64(i)) * 1099511628211
	}
	return n
}

func worker(in <-chan *uint64, out chan<- uint64) {
	var sum uint64
	for p := range in {
		v := mix(*p)
		sum += v
	}
	out <- sum
}

func main() {
	in := make(chan *uint64, 32)
	out := make(chan uint64)
	for range 4 {
		go worker(in, out)
	}
	for i := range 32 {
		p := new(uint64)
		*p = uint64(i)
		in <- p
	}
	close(in)
	var sum uint64
	for range 4 {
		v := <-out
		sum += v
	}
	if sum == 12726673810791596528 {
		println("ok")
	}
}
