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

func fail() *int {
	panic("failed")
}

func main() {
	p, q := cell(1), cell(2)
	defer func() {
		if recover() != nil && *p == 1 && *q == 2 {
			println("ok")
		}
	}()
	p, q = cell(3), fail()
}
