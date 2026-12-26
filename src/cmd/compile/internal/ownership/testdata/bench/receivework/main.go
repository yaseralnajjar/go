// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const iterations = 16_000_000

func sum(in chan *int, c chan int) {
	p := <-in
	n := 0
	for i := range iterations {
		n += i
	}
	c <- n + *p
}

func main() {
	in := make(chan *int, 4)
	c := make(chan int)
	for i := range 4 {
		p := new(int)
		*p = i
		in <- p
	}
	for range 4 {
		go sum(in, c)
	}
	sum := 0
	for range 4 {
		x := <-c
		sum += x
	}
	if sum == 2*iterations*(iterations-1)+6 {
		println("ok")
	}
}
