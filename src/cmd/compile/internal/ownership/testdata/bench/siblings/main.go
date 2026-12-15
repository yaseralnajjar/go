// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const parents = 129
const children = 3 * parents

// Each child creates its own payload. All siblings retain the same
// immutable capture while their parent can finish independently.
func first(i int, ready chan<- int, start <-chan int, out chan<- *int) {
	p := new(3 * i)
	ready <- *p
	<-start
	out <- p
}

func middle(i int, ready chan<- int, start <-chan int, out chan<- *int) {
	p := new(3*i + 1)
	ready <- *p
	<-start
	out <- p
}

func last(i int, ready chan<- int, start <-chan int, out chan<- *int) {
	p := new(3*i + 2)
	ready <- *p
	<-start
	out <- p
}

func launch(i int, ready chan<- int, start <-chan int, out chan<- *int) {
	go first(i, ready, start, out)
	go middle(i, ready, start, out)
	go last(i, ready, start, out)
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
