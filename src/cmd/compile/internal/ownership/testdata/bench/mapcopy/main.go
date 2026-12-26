// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "maps"

func main() {
	const n = 2048
	src := make(map[int]int)
	for i := range n {
		src[i] = i * 3
	}
	dst := make(map[int]int)
	sum := 0
	for i := range 512 {
		src[i] = i + 5
		maps.Copy(dst, src)
		if len(dst) != n {
			return
		}
		sum += dst[i]
		clear(dst)
	}
	if sum == 512*5+511*256 && len(dst) == 0 && len(src) == n {
		println("ok")
	}
}
