// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Compute a histogram and per-bucket totals. Each producer visits all
// buckets in a different order and contributes a distinct weight.
package main

import "sync"

type bucket struct {
	count int
	sum   int
}

const (
	workers = 12
	rounds  = 1 << 20
	stride  = 256
	buckets = 8
)

func main() {
	histogram := new([buckets]bucket)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for id := range workers {
		wg.Go(func() {
			for i := range rounds {
				if i%stride != 0 {
					continue
				}
				k := i/stride + id
				mu.Lock()
				histogram[k&(buckets-1)].count++
				histogram[k&(buckets-1)].sum += id + 1
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	const n = rounds / stride / buckets
	for i := range buckets {
		if histogram[i].count != workers*n || histogram[i].sum != workers*(workers+1)/2*n {
			println("wrong histogram")
			return
		}
	}
	println("ok")
}
