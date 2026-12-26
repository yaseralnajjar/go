// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const parents = 192
const children = parents + parents/2

func regular(i int, ready chan<- int, start <-chan int, out chan<- *int) {
	p := new(i)
	ready <- *p
	<-start
	out <- p
}

func extra(i int, ready chan<- int, start <-chan int, out chan<- *int) {
	p := new(parents + i/2)
	ready <- *p
	<-start
	out <- p
}

// The second site must run once for every parent, including those
// which skipped the first launch. Only executed sites acquire a worker.
func launch(i int, ready chan<- int, start <-chan int, out chan<- *int) {
	if i&1 == 0 {
		go extra(i, ready, start, out)
	}
	go regular(i, ready, start, out)
}

func main() {
	ready := make(chan int)
	start := make(chan int)
	out := make(chan *int)
	for i := range parents {
		go launch(i, ready, start, out)
	}
	var seen [children]bool
	for range children {
		i := <-ready
		if i < 0 || i >= children || seen[i] {
			return
		}
		seen[i] = true
	}
	for range children {
		start <- 1
	}
	for range children {
		p := <-out
		i := *p
		if i < 0 || i >= children || !seen[i] {
			return
		}
		seen[i] = false
	}
	println("ok")
}
