// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build ignore

package main

import "sync"

func main() {
	var wg sync.WaitGroup
	var result [width]int
	const rounds = operations / width
	for round := range batches * rounds {
		for i := range width {
			wg.Go(func() {
				result[i] = round*width + i
			})
		}
		wg.Wait()
		for i, v := range result {
			if v != round*width+i {
				return
			}
		}
		if (round+1)%rounds == 0 {
			checkpoint()
		}
	}
}
