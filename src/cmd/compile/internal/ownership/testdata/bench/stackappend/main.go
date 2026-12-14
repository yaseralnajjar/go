// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func sum(n int) int {
	s := make([]int, 0, 2048)
	for i := range n {
		s = append(s, i)
	}
	total := 0
	for _, v := range s {
		total += v
	}
	return total
}

func main() {
	const trips, n = 1024, 2048
	total := 0
	for range trips {
		total += sum(n)
	}
	if total == trips*n*(n-1)/2 {
		println("ok")
	}
}
