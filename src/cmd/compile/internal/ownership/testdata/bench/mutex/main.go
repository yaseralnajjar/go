// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

const iterations = 1 << 20

var guard sync.Mutex
var total int

func work(done chan int, step int) {
	for range iterations {
		guard.Lock()
		total += step
		guard.Unlock()
	}
	done <- step
}

func main() {
	done := make(chan int)
	for i := range 4 {
		go work(done, i+1)
	}
	for range 4 {
		<-done
	}
	guard.Lock()
	n := total
	guard.Unlock()
	if n == 10*iterations {
		println("ok")
	}
}
