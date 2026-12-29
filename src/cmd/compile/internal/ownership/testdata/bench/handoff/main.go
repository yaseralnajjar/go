// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const exchanges = 100_000

func echo(c chan uint64) {
	for range exchanges {
		v := <-c
		c <- v + 1
	}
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
	if sum == exchanges*(exchanges+1)/2 {
		println("ok")
	}
}
