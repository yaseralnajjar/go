// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// Reuse all three helper threads across several batches. A missed
// acknowledgment loses an input or stalls the receive loop.
const (
	jobs   = 96
	rounds = 1 << 20
)

func sum(out chan<- int, n int) {
	for i := range rounds {
		n += i
	}
	out <- n
}
func main() {
	out := make(chan int, jobs)
	for i := range jobs {
		go sum(out, i)
	}
	total := 0
	for range jobs {
		n := <-out
		total += n
	}
	if total != jobs*rounds*(rounds-1)/2+jobs*(jobs-1)/2 {
		return
	}
	println("ok")
}
