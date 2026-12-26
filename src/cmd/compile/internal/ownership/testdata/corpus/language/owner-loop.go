// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func f() *int { return new(int) }
func main() {
	p := f()
	for i := range 3 {
		q := f()
		*q = *p + i
		p = q
	}
	if *p == 3 {
		println("ok")
	}
}
