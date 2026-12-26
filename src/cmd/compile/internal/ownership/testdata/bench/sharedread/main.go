// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func cell(v int) *int { return new(v) }

//go:noinline
func sum(p, q *int) int { return *p + *q }

func main() {
	const pairs = 1 << 20
	a, b := cell(7), cell(11)
	var q *int
	total := 0
	for i := range pairs {
		if i&1 == 0 {
			q = a
		} else {
			q = b
		}
		total += sum(a, q) + sum(b, q)
	}
	if total == 36*pairs {
		println("ok")
	}
}
