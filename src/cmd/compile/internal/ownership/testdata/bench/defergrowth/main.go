// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func check(s []int, want int) {
	if len(s) == 0 || s[0] != want {
		println("bad")
	}
}

// Three arrays per call. Each older array can independently be
// borrowed through return, or become dead as soon as growth finishes.
func grow(i int) int {
	s := []int{3*i + 1}
	s = append(s, 2, 3, 4, 5, 6, 7, 8)
	if i&1 != 0 {
		defer check(s, 3*i+1)
	}
	s = append(s, s...)
	s[0]++
	if i&2 != 0 {
		defer check(s, 3*i+2)
	}
	s = append(s, s...)
	s[0]++
	return s[0]
}

func main() {
	const n = 1 << 16
	sum := 0
	for i := range n {
		sum += grow(i)
	}
	if sum == 3*n*(n+1)/2 {
		println("ok")
	}
}
