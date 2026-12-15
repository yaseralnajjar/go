// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const pairs = 4096

func produce(out chan<- *int, done chan<- bool) {
	for i := range pairs {
		// Both operands must be evaluated. Either choice conveys i.
		select {
		case out <- new(2 * i):
		case out <- new(2*i + 1):
		}
	}
	done <- true
}

func main() {
	out := make(chan *int)
	done := make(chan bool)
	go produce(out, done)
	for i := range pairs {
		p := <-out
		if *p>>1 != i {
			return
		}
	}
	<-done
	println("ok")
}
