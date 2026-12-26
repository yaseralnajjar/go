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

func check(i int) {
	q := cell(i)
	if *q&1 != 0 {
		panic(*q)
	}
}

func run(i int) (result int) {
	p := cell(i + 1)
	defer func() {
		if r := recover(); r != nil {
			result = *p + 1
		} else {
			result = *p
		}
	}()
	defer check(i)
	if i&2 != 0 {
		panic(i)
	}
	return
}

func main() {
	const n = 1 << 16
	sum := 0
	for i := range n {
		sum += run(i)
	}
	// Three of every four calls panic in the body, a defer or both.
	if sum == n*(n+1)/2+3*n/4 {
		println("ok")
	}
}
