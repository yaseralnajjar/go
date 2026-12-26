// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "golang.org/x/exp/constraints"

func interest[T constraints.Integer](p *T) T { return *p / 20 }

func credit[T constraints.Integer](p *T) { *p += interest(p) }

func balance(p *int, preview bool) int {
	q := p
	if preview {
		return *p + interest(q)
	}
	credit(q)
	return *p
}

func run(out chan *int, preview bool) {
	p := new(40)
	if balance(p, preview) != 42 {
		*p = 0
	}
	out <- p
}

func main() {
	out := make(chan *int)
	go run(out, true)
	go run(out, false)
	a := <-out
	b := <-out
	if *a == 40 && *b == 42 || *a == 42 && *b == 40 {
		println("ok")
	}
}
