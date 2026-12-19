// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

// Consumers run until every producer has finished. Joining the producers
// need not wait for the consumers, which depend on the close.
func main() {
	var producers, consumers sync.WaitGroup
	work := make(chan int)
	results := make(chan int, 4)
	for range 4 {
		consumers.Go(func() {
			sum := 0
			for x := range work {
				sum += x
			}
			results <- sum
		})
	}
	for i := range 256 {
		producers.Go(func() { work <- i })
	}
	producers.Wait()
	close(work)
	consumers.Wait()
	close(results)

	sum := 0
	for v := range results {
		sum += v
	}
	if sum == 255*128 {
		println("ok")
	}
}
