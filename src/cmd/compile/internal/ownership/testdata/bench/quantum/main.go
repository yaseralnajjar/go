// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Time four CPU-bound workers alongside a one-millisecond timer.
package main

import (
	"os"
	"syscall"
	"time"
)

const rounds = 1 << 26

func work(out chan int, key int) {
	s := 0
	for i := range rounds {
		s += i ^ key
	}
	out <- s
}

func main() {
	// Only the interval sampler supplies an argument and a start pipe.
	// Standalone runs must execute the same workload without waiting on stdin.
	sample := len(os.Args) > 1
	if sample {
		b := make([]byte, 1)
		println("ready")
		if n, e := syscall.Read(0, b); n != 1 || e != nil {
			return
		}
	}
	done := make(chan int, 4)
	for i := range 4 {
		go work(done, i)
	}
	for range 16 {
		time.Sleep(time.Millisecond)
		if sample {
			println("tick")
		}
	}
	sum := 0
	for range 4 {
		n := <-done
		sum += n
	}
	if sum == 4*rounds*(rounds-1)/2 {
		if sample {
			println("pass")
		} else {
			println("ok")
		}
	}
}
