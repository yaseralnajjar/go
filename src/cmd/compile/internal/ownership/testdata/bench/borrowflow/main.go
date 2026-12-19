// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type counters struct{ left, right int }

var label = initialize()

func initialize() int { return 1 }

//go:noinline
func cell(i int) *counters {
	p := new(counters)
	p.left = i
	return p
}

//go:noinline
func step(dst, src *int, name string) {
	if name == "count" {
		*dst = *src + 1
	}
}

func main() {
	const iterations = 1_000_000
	p := cell(label)
	for range iterations {
		src := &p.left
		dst := &p.right
		step(dst, src, "count")
		p = cell(p.right)
	}
	if p.left == iterations+1 {
		println("ok")
	}
}
