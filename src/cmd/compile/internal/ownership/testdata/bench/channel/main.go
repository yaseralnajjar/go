// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func exchange(i int) int {
	c := make(chan int, 2)
	c <- i
	c <- i + 1
	a := <-c
	c <- i + 2
	close(c)
	b := <-c
	d := <-c
	return a + b + d
}

func main() {
	const n = 1_000_000
	var sum int64
	for i := range n {
		sum += int64(exchange(i))
	}
	if sum == 3*n*(n+1)/2 {
		println("ok")
	}
}
