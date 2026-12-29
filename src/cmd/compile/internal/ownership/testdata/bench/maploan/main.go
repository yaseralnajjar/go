// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func count(m map[int]int, key int) int {
	m[key]++
	return m[key]
}

func main() {
	m := make(map[int]int)
	sum := 0
	for i := range 1 << 21 {
		sum += count(m, i&2047)
	}
	if sum == 2048*1024*1025/2 && len(m) == 2048 {
		println("ok")
	}
}
