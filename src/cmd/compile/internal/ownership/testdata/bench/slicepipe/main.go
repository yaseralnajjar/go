// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// fill records the sequence number in the first eight bytes. Appending
// at the receiver should use the last two slots of the same allocation.
func fill(s []uint64, i int) {
	s[0] = uint64(i)
	s[1] = uint64(i + 1)
}

func worker(in <-chan []uint64, out chan<- uint64) {
	var total uint64
	for s := range in {
		s = append(s, s[0]+1, s[1]+1)
		for _, v := range s {
			total += v
		}
	}
	out <- total
}

func main() {
	const count = 1 << 15
	in := make(chan []uint64, 4)
	out := make(chan uint64)
	for range 2 {
		go worker(in, out)
	}
	for i := range count {
		s := make([]uint64, 2, 4)
		fill(s, i)
		in <- s
	}
	close(in)
	x := <-out
	y := <-out
	if x+y == 2*count*(count+1) {
		println("ok")
	}
}
