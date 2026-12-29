// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const exchanges = 100_000

//go:noinline
func page(n uint64) *[2048]uint64 {
	p := new([2048]uint64)
	p[2047] = n
	return p
}

func echo(c chan uint64) {
	a := page(2)
	b := page(3)
	for range exchanges {
		v := <-c
		c <- v + a[2047] + b[2047]
	}
	// Keep both owners live through the last rendezvous.
	<-c
	c <- a[2047] + b[2047]
}

func main() {
	c := make(chan uint64)
	go echo(c)
	var sum uint64
	for i := range exchanges {
		c <- uint64(i)
		got := <-c
		sum += got
	}
	if sum == exchanges*(exchanges-1)/2 + 5*exchanges {
		println("ok")
	}
}
