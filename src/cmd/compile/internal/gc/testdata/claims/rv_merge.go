// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_merge uses a large variable without pointers only on the way to a panic,
// where a variable with claims is not used any more. Both must not share their
// place in the frame, because the exit code after recover gives up the claims.
package main

import (
	"unsafe"

	"progs/live"
)

type item struct {
	v    int
	next *item
}

type table struct{ a [5]*item }

//go:noinline
func newItem(v int) *item { return &item{v: v} }

//go:noinline
func use(p *item) int { return p.v }

//go:noinline
func share(i int, k uint, other *item) (r int) {
	defer func() { recover() }()
	var x table
	x.a[1] = newItem(i)
	x.a[2] = newItem(i + 1)
	n := use(x.a[1])
	if n < 0 {
		return n + use(x.a[2])
	}
	var y [5]uintptr
	y[1] = uintptr(unsafe.Pointer(other))
	y[2] = uintptr(unsafe.Pointer(other))
	n += use(other)
	n += int(y[k&3] & 1)
	if n < 0 {
		return n
	}
	panic("stop")
}

func round(i int) {
	p := newItem(i)
	share(i, uint(i), p)
	live.Churn()
	live.Check(p.v == i, "object of the caller")
	q := newItem(-1)
	live.Check(p.v == i && q.v == -1, "object of the caller")
}

func main() { live.Open("rv_merge", "claims of frames that a panic goes through", round) }
