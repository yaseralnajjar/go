// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func cell(v int) *int {
	p := new(int)
	*p = v
	return p
}

func main() {
	const iterations = 1_000_000
	p := cell(0)
	for range iterations {
		p = cell(*p + 1)
	}
	if *p == iterations {
		println("ok")
	}
}
