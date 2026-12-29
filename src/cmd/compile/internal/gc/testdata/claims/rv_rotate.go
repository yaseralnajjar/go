// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_rotate appends an element of a slice to the same slice, after the slice has
// given it up. The slice grows from a buffer in the frame, and growing gives up
// what the buffer contains.
package main

import "progs/live"

type item struct {
	v    int
	next *item
}

//go:noinline
func newItem(v int) *item { return &item{v: v} }

//go:noinline
func rotate(v, n int) []*item {
	var s []*item
	s = append(s, newItem(v))
	s = append(s, newItem(v+1))
	s = append(s, newItem(v+2))
	for range n {
		p := s[0]
		s = s[1:]
		s = append(s, p)
	}
	return s
}

func round(i int) {
	for n := range 9 {
		s := rotate(i, n)
		live.Churn()
		live.Check(len(s) == 3, "length")
		for j, p := range s {
			live.Check(p.v == i+(j+n)%3, "element")
		}
	}
}

func main() { live.Main("rv_rotate", round) }
