// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const exchanges = 100_000

func send(a, b chan uint64) {
	for i := range exchanges {
		select {
		case a <- uint64(i):
		case b <- uint64(i + 1):
		}
	}
}

func main() {
	a := make(chan uint64)
	b := make(chan uint64)
	go send(a, b)
	var sum uint64
	for i := range exchanges {
		select {
		case x := <-a:
			if x != uint64(i) {
				return
			}
			sum += x
		case x := <-b:
			if x != uint64(i+1) {
				return
			}
			sum += x - 1
		}
	}
	if sum == exchanges*(exchanges-1)/2 {
		println("ok")
	}
}
