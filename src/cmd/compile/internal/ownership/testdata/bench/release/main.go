// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func fresh(n int64) *int64 {
	p := new(int64)
	*p = n
	return p
}

//go:noinline
func value(n int64) int64 {
	if n&3 == 0 {
		return 1
	}
	p := fresh(n)
	if *p&1 == 0 {
		return *p + 1
	}
	return *p - 1
}

func main() {
	var sum int64
	for i := range 1_000_000 {
		sum += value(int64(i))
	}
	if sum == 375000000000 {
		println("ok")
	}
}
