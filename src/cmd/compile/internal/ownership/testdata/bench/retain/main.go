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

func check(p *int, want int) {
	if *p != want {
		println("bad")
	}
}

const half = 500_000

func advance() int {
	p := cell(1)
	defer check(p, 1)
	for range half {
		p = cell(*p + 1)
	}
	defer check(p, half+1)
	for range half {
		p = cell(*p + 1)
	}
	return *p
}

func main() {
	if advance() == 2*half+1 {
		println("ok")
	}
}
