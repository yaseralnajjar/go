// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"example.org/ownership-compatibility/buckets"
	"golang.org/x/exp/constraints"
)

func add[T constraints.Integer](p *T, n T) { *p += n }

func run(out chan int, n int) {
	p := new(buckets.Pair)
	for range n {
		add(buckets.Total(p), 2)
	}
	out <- p.Right.Bytes
}

func main() {
	out := make(chan int)
	go run(out, 17)
	go run(out, 4)
	if <-out+<-out == 42 {
		println("ok")
	}
}
