// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

const iterations = 16_000_000

func main() {
	var wg sync.WaitGroup
	var results [4]int
	for i := range 4 {
		wg.Go(func() {
			x := i
			for j := range iterations {
				x += j
			}
			results[i] = x
		})
	}
	wg.Wait()
	for i := range 4 {
		if results[i] != iterations*(iterations-1)/2+i {
			return
		}
	}
	println("ok")
}
