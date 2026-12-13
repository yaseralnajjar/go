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
	for i := range 4 {
		if i == 1 {
			continue
		}
		p = cell(*p + i)
	}
	if *p == 6 {
		println("ok")
	}
}
