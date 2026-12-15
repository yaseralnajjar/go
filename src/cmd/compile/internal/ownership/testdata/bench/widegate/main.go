// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const workers = 257

func wait(ready chan<- int, start, stop <-chan int, result chan<- int, i int) {
	ready <- i
	select {
	case <-start:
		result <- i
	case <-stop:
		result <- -1
	}
}

func main() {
	ready := make(chan int)
	start := make(chan int)
	stop := make(chan int)
	result := make(chan int)
	for i := range workers {
		go wait(ready, start, stop, result, i)
	}

	var started, finished [workers]bool
	for range workers {
		i := <-ready
		if i < 0 || i >= workers || started[i] {
			return
		}
		started[i] = true
	}
	close(start)
	for range workers {
		i := <-result
		if i < 0 || i >= workers || finished[i] {
			return
		}
		finished[i] = true
	}
	println("ok")
}
