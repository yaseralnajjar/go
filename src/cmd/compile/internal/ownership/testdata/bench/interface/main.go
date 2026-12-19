// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type operation interface{ Apply(int) int }

type add int
type subtract int
type multiply uint16
type negate bool

func (n add) Apply(x int) int      { return int(n) + x }
func (n subtract) Apply(x int) int { return int(n) - x }
func (n multiply) Apply(x int) int { return int(n) * x }
func (n negate) Apply(x int) int {
	if n {
		return -x
	}
	return x
}

//go:noinline
func apply(i int) int {
	x := i & 1023
	var op operation = add(x)
	if i&3 == 1 {
		op = subtract(x)
	} else if i&3 == 2 {
		op = multiply(x)
	} else if i&3 == 3 {
		op = negate(i&4 == 0)
	}
	return op.Apply(i & 7)
}

func main() {
	var sum int64
	for i := range 1_000_000 {
		sum += int64(apply(i))
	}
	if sum == 768306464 {
		println("ok")
	}
}
