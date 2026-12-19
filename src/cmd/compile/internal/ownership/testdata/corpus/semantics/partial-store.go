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
	p := new(int)
	*p = 1
	a := []*int{p}
	i := len(a)
	defer func() {
		if recover() != nil && *p == 2 && *a[0] == 1 {
			println("ok")
		}
	}()
	p, a[i] = cell(2), cell(3)
}
