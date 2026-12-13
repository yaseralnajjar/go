// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "example.org/resultlookup/leaf"

//go:noinline
func iterations() int { return 1_000_000 }

func main() {
	var table [4]uint64
	for i := range table {
		table[i] = uint64(i)
	}
	n := iterations()
	var sum uint64
	var hits int
	for i := range n {
		value, ok := leaf.Lookup(table[:], uint64(i%5))
		if ok {
			hits++
			sum += value
		}
	}
	if hits == n/5*4 && sum == uint64(n/5*6) {
		println("ok")
	}
}
