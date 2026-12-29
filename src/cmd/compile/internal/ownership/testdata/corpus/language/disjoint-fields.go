// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type P struct{ x, y int }

func add(a, b *int) { *a++; *b++ }
func main() {
	p := new(P)
	add(&p.x, &p.y)
	if p.x+p.y == 2 {
		println("ok")
	}
}
