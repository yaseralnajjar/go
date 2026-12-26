// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func check(i int) {
	if i < 0 || i >= 8 {
		println("bad argument")
	}
}

//go:noinline
func sumUntil(stop int) int {
	sum := 0
	for i := range 8 {
		if i == stop {
			return sum
		}
		defer check(i)
		sum += i
	}
	return sum
}

func main() {
	total := 0
	for i := range 90_000 {
		total += sumUntil(i % 9)
	}
	// The nine stopping points contribute 0+0+1+3+6+10+15+21+28.
	if total == 840_000 {
		println("ok")
	}
}
