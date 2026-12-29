// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"example.org/ownership-compatibility/buckets"
	"golang.org/x/exp/constraints"
)

func record[T constraints.Integer](count, total *T, size T) {
	*count++
	*total += size
}

func tally(out chan int, n int) {
	var stats buckets.Pair
	left := &stats.Left.Bytes
	right := &stats.Right.Bytes
	total := right
	for range n {
		count := left
		size := total
		record(count, size, 6)
	}
	out <- *left + stats.Right.Bytes
}

func main() {
	out := make(chan int)
	go tally(out, 2)
	go tally(out, 4)
	if <-out+<-out == 42 {
		println("ok")
	}
}
