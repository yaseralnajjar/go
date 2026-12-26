// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type sample struct {
	value, bias int64
}

//go:noinline
func total(p *sample) int64 {
	read := func() int64 { return p.value + p.bias }
	var sum int64
	for i := range 1_000_000 {
		p.value = int64(i)
		sum += read()
	}
	return sum
}

func main() {
	p := new(sample)
	p.bias = 17
	if total(p) == 500016500000 {
		println("ok")
	}
}
