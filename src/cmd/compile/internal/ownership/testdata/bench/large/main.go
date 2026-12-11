// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func page(i int) *[512]int {
	p := new([512]int)
	p[511] = i
	return p
}

func main() {
	sum := 0
	for i := 0; i < 16384; i++ {
		p := page(i)
		sum += p[0] + p[511]
	}
	if sum == 134209536 {
		println("ok")
	}
}
