// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

const producers = 129

func main() {
	var wg sync.WaitGroup
	queue := make(chan *int, producers)
	for i := range producers {
		wg.Go(func() {
			p := new(i)
			queue <- p
		})
	}
	wg.Wait()
	close(queue)

	var seen [producers]bool
	var count int
	for p := range queue {
		i := *p
		if i < 0 || i >= producers || seen[i] {
			return
		}
		seen[i] = true
		count++
	}
	if count == producers {
		println("ok")
	}
}
