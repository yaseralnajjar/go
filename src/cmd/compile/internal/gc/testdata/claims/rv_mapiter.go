// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_mapiter iterates over maps with functions of the runtime that packages
// outside of the standard library use with go:linkname.
package main

import (
	"strconv"
	"unsafe"

	"progs/live"
	"progs/rv_link"
)

//go:noinline
func check(m map[string]*int, i, n int, fields func(m any, f func(key, elem unsafe.Pointer))) {
	for range 3 {
		count := 0
		fields(m, func(key, elem unsafe.Pointer) {
			v := **(**int)(elem)
			live.Check(*(*string)(key) == strconv.Itoa(v), "element")
			count++
		})
		live.Churn()
		live.Check(count == n, "number of elements")
	}
	for j := range n {
		p := m[strconv.Itoa(i+j)]
		live.Check(p != nil && *p == i+j, "map after the iteration")
	}
}

func round(i int) {
	for _, n := range []int{1, 8, 40} {
		m := map[string]*int{}
		for j := range n {
			v := i + j
			m[strconv.Itoa(v)] = &v
		}
		if n == 1 {
			check(m, i, n, rv_link.First)
		}
		check(m, i, n, rv_link.Fields)
		check(m, i, n, rv_link.Calls)
	}
}

func main() { live.Main("rv_mapiter", round) }
