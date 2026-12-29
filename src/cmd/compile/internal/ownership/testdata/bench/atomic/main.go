// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync/atomic"

const iterations = 1 << 20

var counter uint64

func worker(done chan int) {
	for range iterations {
		atomic.AddUint64(&counter, 1)
	}
	done <- 1
}

func main() {
	done := make(chan int)
	for range 4 {
		go worker(done)
	}
	for range 4 {
		<-done
	}
	if atomic.LoadUint64(&counter) == 4*iterations {
		println("ok")
	}
}
