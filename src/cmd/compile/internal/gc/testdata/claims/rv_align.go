// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_align rounds the address of a new object up with a division, in one
// expression as package unsafe demands.
package main

import (
	"unsafe"

	"progs/live"
)

//go:noinline
func newBytes(n int) *[256]byte {
	b := new([256]byte)
	b[0] = byte(n)
	return b
}

//go:noinline
func divide(n int, a uintptr) *byte {
	p := newBytes(n)
	return (*byte)(unsafe.Pointer((uintptr(unsafe.Pointer(p)) + a - 1) / a * a))
}

//go:noinline
func shift(n int, a uint) *byte {
	p := newBytes(n)
	return (*byte)(unsafe.Pointer((uintptr(unsafe.Pointer(p)) + 1<<a - 1) >> a << a))
}

func round(i int) {
	q := shift(i, 5)
	*q = 9
	p := divide(i, 48)
	*p = 7
	live.Churn()
	live.Check(*p == 7, "division")
	live.Check(*q == 9, "shift")
}

func main() { live.Main("rv_align", round) }
