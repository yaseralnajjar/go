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
	p := cell(1)
	q := p
	*q = 2
	if *p == 2 {
		println("ok")
	}
}
