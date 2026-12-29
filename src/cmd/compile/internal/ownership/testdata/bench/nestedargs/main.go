// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func cell(x int) *int {
	p := new(int)
	*p = x
	return p
}

//go:noinline
func read(p *int) int { return *p }

//go:noinline
func combine(a *int, b int, c *int) int { return *a + b + *c }

func main() {
	const rounds = 1 << 15
	sum := 0
	for i := range rounds {
		n := combine(cell(4*i), read(cell(4*i+1)), cell(4*i+2))
		if i&1 == 0 && read(cell(4*i+3)) != 4*i+3 {
			return
		}
		sum += n
	}
	if sum == rounds*(6*rounds-3) {
		println("ok")
	}
}
