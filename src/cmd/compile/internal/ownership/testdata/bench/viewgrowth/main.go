// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// Hold independently addressable windows through two growths. Only
// the two views of the first array should see writes through each other.
//
//go:noinline
func sum(i int) int {
	var s []int
	s = append(s, 3*i, 2, 3, 4, 5, 6, 7, 8)
	first := s
	one := s[:1]
	s = append(s, s...)
	s[0] += 2
	second := s[:8]
	s = append(s, second...)
	s[0]++
	one[0]++
	return first[0] + second[0] + s[0]
}

func main() {
	const n = 1 << 16
	total := 0
	for i := range n {
		total += sum(i)
	}
	if total == 3*n*(3*n+1)/2 {
		println("ok")
	}
}
