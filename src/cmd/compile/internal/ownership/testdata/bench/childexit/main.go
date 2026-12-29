// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "runtime"

func stop(n int) {
	if n&1 == 0 {
		runtime.Goexit()
	}
}

func child(c chan int, n int) {
	p := new(n)
	c <- *p
	stop(n)
	c <- 1
}

func parent(c chan int, n int) {
	go child(c, n)
}

func main() {
	const count = 1024
	c := make(chan int)
	sum := 0
	for n := range count {
		go parent(c, n)
		sum += <-c
		if n&1 != 0 {
			sum += <-c
		}
	}
	if sum == count*count/2 {
		println("ok")
	}
}
