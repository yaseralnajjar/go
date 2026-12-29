// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func main() {
	const n = 1 << 16
	var s []int
	s = append(s, 0)
	total := 0
	for i := range n {
		old := s
		s = append(s, i+1)
		s[0]++
		// A full array keeps its old counter. With spare capacity the
		// increment is visible through both headers.
		before := old[0]
		if len(old) < cap(old) {
			before--
		}
		if before != i || len(old) != i+1 {
			return
		}
		if len(old) > 1 {
			total += old[len(old)-1]
		}
	}
	// The first element is reserved for the counter.
	if s[0] == n && total == n*(n-1)/2 {
		println("ok")
	}
}
