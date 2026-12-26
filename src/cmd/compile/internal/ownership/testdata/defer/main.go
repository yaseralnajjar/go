// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "example.org/check/helper"

func trace(p *int, n int) { *p = *p*10 + n }

func inc(p *int) int {
	*p++
	return *p
}

func cell() *int { return new(int) }

func owner() *int {
	p := cell()
	defer trace(p, 4)
	*p = 3
	return p
}

func named() (r int) {
	defer trace(&r, 7)
	return 6
}

func saved(p *int) int {
	defer trace(p, 8)
	return *p
}

func work(p *int, b bool, n int) {
	if n < 0 {
		return
	}
	defer trace(p, 1)
	if b {
		defer trace(p, 2)
		if n == 0 {
			return
		}
	} else {
		defer trace(p, 3)
	}
	defer trace(p, 4)
}

func move(b bool) int {
	p := cell()
	if b {
		defer trace(p, 1)
		return 1
	}
	q := p
	*q = 2
	return *q
}

func other(b bool) int {
	p := cell()
	if b {
		*p = 4
	} else {
		defer trace(p, 1)
		return 3
	}
	q := p
	return *q
}

func generic[T ~int](dst *T, digit T) { *dst = *dst*10 + digit }

func slice(s []int) {
	if len(s) > 0 {
		s[0]++
	}
}

func across(dst *int, run bool) {
	if run {
		x := 1
		defer helper.Read(dst, &x)
		x = 7
	}
	defer generic(dst, 2)
}

func observe(dst *int, s []int) {
	if len(s) > 0 {
		*dst = s[0]
	}
}

func localSlice(dst *int) {
	var a [1]int
	defer observe(dst, a[:])
	defer slice(a[:])
	a[0] = 3
}

func pair(dst *int, a, b int) int {
	*dst = 100**dst + 10*a + b
	return *dst
}

func snapshots(dst *int) {
	n := 7
	defer trace(dst, n)
	n++
	defer trace(dst, n)
	var seq int
	defer pair(dst, inc(&seq), inc(&seq))
}

func main() {
	var v int
	snapshots(&v)
	if v != 1287 {
		return
	}
	v = 0
	across(&v, true)
	if v != 27 {
		return
	}
	v = 0
	across(&v, false)
	if v != 2 {
		return
	}
	localSlice(&v)
	if v != 4 {
		return
	}
	v = 0
	work(&v, true, 0)
	if v != 21 || move(true) != 1 || move(false) != 2 || other(false) != 3 || other(true) != 4 {
		return
	}
	v = 0
	work(&v, false, 1)
	if v != 431 {
		return
	}
	work(&v, true, -1)
	if v != 431 {
		return
	}
	p := owner()
	if *p != 34 || named() != 67 || saved(p) != 34 || *p != 348 {
		return
	}
	x := 0
	defer println("last")
	defer trace(&x, inc(&x))
	if x == 1 {
		println("pass")
	}
}
