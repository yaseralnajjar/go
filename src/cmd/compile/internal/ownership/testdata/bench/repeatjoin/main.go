// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

const workers, rounds = 64, 128

func main() {
	var wg sync.WaitGroup
	var result [workers]int
	for round := range rounds {
		for i := range workers {
			wg.Go(func() {
				result[i] = round*workers + i
			})
		}
		wg.Wait()
	}
	for i, x := range result {
		if x != (rounds-1)*workers+i {
			return
		}
	}
	println("ok")
}
