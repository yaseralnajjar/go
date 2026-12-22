// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "time"

const messages = 1 << 16

func send(out chan<- int) {
	for i := range messages {
		out <- i
	}
}

// One long deadline per exchange. A receiver that parks has to
// withdraw the timer before it can start the next iteration.
func main() {
	in := make(chan int)
	go send(in)
	for i := range messages {
		select {
		case n := <-in:
			if n != i {
				return
			}
		case <-time.After(time.Hour):
			return
		}
	}
	println("ok")
}
