// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "slices"

func main() {
	const size = 4096
	x := make([]int, size)
	for offset := range 256 {
		// Each odd multiplier permutes all residues modulo size.
		for i := range x {
			x[i] = (i*(2*offset+1) + offset) % size
		}
		slices.Sort(x)
		for i, v := range x {
			if i != v {
				return
			}
		}
	}
	println("ok")
}
