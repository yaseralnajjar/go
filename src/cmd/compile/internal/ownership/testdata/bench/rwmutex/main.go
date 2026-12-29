// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

const iterations = 1 << 20
const stride = 16

var mu sync.RWMutex
var stats struct {
	count int
	bytes int
}

// Every snapshot must describe a committed update, and a reader
// must never observe the sequence number moving backwards.
func work(done chan int, id int) {
	last := 0
	fault := 0
	for i := range iterations {
		if i&(stride-1) != 0 {
			continue
		}
		if id == 0 {
			mu.Lock()
			stats.count++
			stats.bytes += 42
			mu.Unlock()
		} else {
			mu.RLock()
			n := stats.count
			b := stats.bytes
			mu.RUnlock()
			if n < last || b != 42*n {
				fault++
			}
			last = n
		}
	}
	done <- fault
}

func main() {
	done := make(chan int)
	for id := range 4 {
		go work(done, id)
	}
	fault := 0
	for range 4 {
		fault += <-done
	}
	mu.RLock()
	n := stats.count
	b := stats.bytes
	mu.RUnlock()
	if fault == 0 && n == iterations/stride && b == 42*n {
		println("ok")
	}
}
