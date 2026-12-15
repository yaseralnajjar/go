// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

const pairs = 129

func main() {
	var wg sync.WaitGroup
	queue := make(chan int)
	result := make(chan int, pairs)
	// Every receiver needs a sender from beyond the first 129 launches.
	for i := range 2 * pairs {
		wg.Go(func() {
			if i < pairs {
				x := <-queue
				result <- x
			} else {
				queue <- i - pairs
			}
		})
	}
	wg.Wait()
	var seen [pairs]bool
	for range pairs {
		i := <-result
		if i < 0 || i >= pairs || seen[i] {
			return
		}
		seen[i] = true
	}
	println("ok")
}
