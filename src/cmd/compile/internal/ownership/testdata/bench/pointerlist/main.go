// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type point struct{ x, y int }

//go:noinline
func batch(n int) int {
	var list []*point
	for i := range n {
		p := new(point)
		p.x = i
		p.y = i + 1
		list = append(list, p)
	}
	sum := 0
	for _, p := range list {
		sum += p.x + p.y
	}
	return sum
}

func main() {
	const n = 8192
	for range 8 {
		if batch(n) != n*n {
			return
		}
	}
	println("ok")
}
