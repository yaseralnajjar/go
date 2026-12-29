// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "maps"

func main() {
	const n = 2048
	a := make(map[int]int)
	b := make(map[int]int)
	for i := range n {
		a[i] = i * 3
		b[n-1-i] = (n - 1 - i) * 3
	}
	for i := range 512 {
		a[i] = i + 7
		b[i] = i + 7
		if !maps.Equal(a, b) {
			return
		}
	}
	b[0] = 0
	if !maps.Equal(a, b) {
		println("ok")
	}
}
