// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type bucket struct {
	key   int
	total int
}

type counts [1024]bucket

//go:noinline
func low(p *counts) *int { return &p[0].total }

//go:noinline
func high(p *counts) *int { return &p[1023].total }

//go:noinline
func accumulate(p *counts, delta int) {
	left := low(p)
	right := high(p)
	*left += delta
	*right += delta + 1
}

//go:noinline
func makeCounts() *counts { return new(counts) }

func main() {
	const iterations = 1_000_000
	c := makeCounts()
	for i := range iterations {
		accumulate(c, i&7)
	}
	if *low(c) == 3_500_000 && *high(c) == 4_500_000 {
		println("ok")
	}
}
