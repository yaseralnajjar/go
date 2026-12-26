// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type N struct {
	v    int
	next *N
}

func main() {
	p := new(N)
	p.next = new(N)
	p.next.v = 7
	if p.next.v == 7 {
		println("ok")
	}
}
