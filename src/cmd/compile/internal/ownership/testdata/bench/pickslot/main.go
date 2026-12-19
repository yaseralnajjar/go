// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func cell(i int) *int { return new(i) }

func main() {
	const count = 1 << 16
	total := 0
	for i := range count {
		a := cell(4 * i)
		b := cell(4*i + 2)
		p := a
		if i%2 != 0 {
			p = b
		}
		*p++
		total += *p
	}
	if total == 2*count*count {
		println("ok")
	}
}
