// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sort"

func find(data []int, target int) int {
	return sort.Search(len(data), func(i int) bool {
		return data[i] >= target
	})
}

func main() {
	b := make([]int, 1024)
	for i := range b {
		b[i] = 2 * i
	}
	total := 0
	for i := range 1 << 18 {
		target := i & 2047
		got := find(b, target)
		if got != (target+1)/2 {
			return
		}
		total += got
	}
	if total == 1<<27 {
		println("ok")
	}
}
