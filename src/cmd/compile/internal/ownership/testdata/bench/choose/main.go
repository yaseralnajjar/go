// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type counts struct{ odd, even, all int }

//go:noinline
func count(p *counts, n int) {
	var dst *int
	for i := range n {
		if i&1 == 0 {
			dst = &p.even
		} else {
			dst = &p.odd
		}
		p.all++
		*dst++
	}
}

func main() {
	const n = 16_000_001
	c := new(counts)
	count(c, n)
	if c.all == n && c.even == n/2+1 && c.odd == n/2 {
		println("ok")
	}
}
