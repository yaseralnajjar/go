// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type sample float32

// Update a fixed set of counters. All deltas and totals are exactly
// representable, including when the compiler fuses arithmetic.
func main() {
	const buckets, n = 256, 1 << 20
	m := make(map[int]sample)
	for i := range n {
		m[i&(buckets-1)] += 0.25
	}
	var sum float64
	for i := range buckets {
		sum += float64(m[i])
	}
	if sum == n/4 && len(m) == buckets {
		println("ok")
	}
}
