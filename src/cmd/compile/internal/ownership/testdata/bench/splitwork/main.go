// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const parents = 128
const children = parents * 2

func send(lo, hi int, ready chan<- int, start <-chan int, out chan<- *int) {
	if hi != lo+1 {
		return
	}
	p := new(lo)
	ready <- *p
	<-start
	out <- p
}

func split(lo, hi int, ready chan<- int, start <-chan int, out chan<- *int) {
	mid := lo + 1
	go send(lo, mid, ready, start, out)
	lo = mid
	go send(lo, hi, ready, start, out)
}

func main() {
	ready := make(chan int)
	start := make(chan int)
	out := make(chan *int)
	for i := range parents {
		go split(2*i, 2*i+2, ready, start, out)
	}
	var pending [children]bool
	for range children {
		id := <-ready
		if id < 0 || id >= children || pending[id] {
			return
		}
		pending[id] = true
	}
	for range children {
		start <- 1
	}
	for range children {
		p := <-out
		id := *p
		if id < 0 || id >= children || !pending[id] {
			return
		}
		pending[id] = false
	}
	println("ok")
}
