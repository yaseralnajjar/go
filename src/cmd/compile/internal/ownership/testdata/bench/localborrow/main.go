// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func add(p *int64, n int64) int64 {
	*p += n
	return *p
}

func main() {
	var value, sum int64
	p := &value
	for range 1_000_000 {
		sum += add(p, 1)
	}
	if sum == 500000500000 {
		println("ok")
	}
}
