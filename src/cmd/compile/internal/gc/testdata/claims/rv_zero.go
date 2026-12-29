// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_zero clears variables and objects that only a copy has written since they
// were made. The copies are so large that the compiler calls memmove.
package main

import "progs/live"

type item struct{ v int }

type record struct {
	p   *item
	buf [2048]byte
}

//go:noinline
func fill(b []byte) {
	for i := range b {
		b[i] = 0xff
	}
}

//go:noinline
func check(x *record) bool {
	for _, b := range x.buf {
		if b != 0 {
			return false
		}
	}
	return x.p == nil
}

//go:noinline
func variable() (int, bool) {
	var y [2048]byte
	fill(y[:])
	var x record
	copy(x.buf[:], y[:])
	n := int(x.buf[3])
	x = record{}
	return n, check(&x)
}

//go:noinline
func object() (int, *record) {
	var y [2048]byte
	fill(y[:])
	x := new(record)
	copy(x.buf[:], y[:])
	n := int(x.buf[3])
	*x = record{}
	return n, x
}

func round(i int) {
	n, ok := variable()
	live.Check(n == 0xff, "copy to a variable")
	live.Check(ok, "variable is not zero")
	n, x := object()
	live.Check(n == 0xff, "copy to an object")
	live.Check(check(x), "object is not zero")
}

func main() { live.Main("rv_zero", round) }
