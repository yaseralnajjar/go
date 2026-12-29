// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const exchanges = 100_000

func collect(c chan uint64) {
	var samples []uint64
	for range exchanges {
		v := <-c
		samples = append(samples, v)
		c <- uint64(len(samples))
	}
	var sum uint64
	for _, sample := range samples {
		sum += sample
	}
	c <- sum
}

func main() {
	c := make(chan uint64)
	go collect(c)
	var lengths uint64
	for i := range exchanges {
		c <- uint64(i)
		n := <-c
		lengths += n
	}
	sum := <-c
	if sum == exchanges*(exchanges-1)/2 && lengths == exchanges*(exchanges+1)/2 {
		println("ok")
	}
}
