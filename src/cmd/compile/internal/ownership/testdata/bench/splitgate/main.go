// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

const workers = 64

// Retain the input and the exact array across the worker barrier.
// Each worker contributes its own distinct byte to the result.
func split(id int, ready chan<- int, start <-chan int, out chan<- int) {
	b := []byte{'a', ',', byte(id + 64), ',', 'z'}
	s := string(b)
	parts := strings.Split(s, ",")
	ready <- id
	<-start
	x := strings.Join(parts, "")
	n := -1
	if len(x) == 3 && x[0] == 'a' && x[2] == 'z' {
		n = int(x[1]) - 64
	}
	out <- n
}

func main() {
	ready := make(chan int)
	start := make(chan int)
	out := make(chan int)
	for i := range workers {
		go split(i, ready, start, out)
	}
	var seen [workers]bool
	for range workers {
		i := <-ready
		if i < 0 || i >= workers || seen[i] {
			return
		}
		seen[i] = true
	}
	close(start)
	for range workers {
		i := <-out
		if i < 0 || i >= workers || !seen[i] {
			return
		}
		seen[i] = false
	}
	println("ok")
}
