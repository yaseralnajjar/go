// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func page(n int) *[512]int {
	p := new([512]int)
	p[511] = n
	return p
}

//go:noinline
func larger(n int) *[513]int {
	p := new([513]int)
	p[512] = n
	return p
}

func main() {
	const iterations = 4096
	sum := 0
	for i := 0; i < iterations; i++ {
		a := page(i)
		b := page(i + 1)
		c := larger(i + 2)
		sum += a[0] + a[511] + b[0] + b[511] + c[0] + c[512]
	}
	if sum == 3*iterations*(iterations+1)/2 {
		println("ok")
	}
}
