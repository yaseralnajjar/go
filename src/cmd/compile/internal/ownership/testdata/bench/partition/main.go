// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "slices"

//go:noinline
func reverseBoth(left, right []int) {
	slices.Reverse(left)
	slices.Reverse(right)
}

func rotate(s []int, k int) {
	if k >= 0 && k <= len(s) {
		reverseBoth(s[:k:k], s[k:])
		slices.Reverse(s)
	}
}

func main() {
	b := make([]int, 4096, 8192)
	for i := range b {
		b[i] = i
	}
	for range 2 {
		for i := range b {
			rotate(b, i)
		}
	}
	for i, v := range b {
		if i != v {
			return
		}
	}
	println("ok")
}
