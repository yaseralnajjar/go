// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_recover recovers from a panic after the stack has moved. The function that
// panicked has a variable with pointers into its own frame, which nothing uses
// after the panic except the exit code that gives up claims.
package main

import "progs/live"

type item struct {
	v    int
	next *item
}

type pair struct {
	a [2]*item
	n [3]int
}

//go:noinline
func newItem(v int) *item { return &item{v: v} }

// deep uses about n KB of stack.
//
//go:noinline
func deep(n int) int {
	var b [1024]byte
	b[n%1024] = byte(n)
	if n == 0 {
		return int(b[0])
	}
	return deep(n-1) + int(b[(n+1)%1024])
}

//go:noinline
func use(p *item) int { return p.v }

var kept [][]*item

//go:noinline
func fill(i int) {
	kept = nil
	for j := range 64 {
		s := make([]*item, 512)
		for k := range s {
			s[k] = newItem(i + j + k)
		}
		kept = append(kept, s)
	}
}

//go:noinline
func locals(i, k int) (r int) {
	defer func() {
		recover()
		deep(200)
		fill(i)
	}()
	y := item{v: i}
	z := item{v: i + 1}
	var x pair
	x.a[k&1] = &y
	x.a[(k+1)&1] = &z
	x.n[k%3] = i
	r = use(x.a[i&1]) + x.n[i%3]
	if i >= 0 {
		panic("stop")
	}
	return r + x.a[k&1].v
}

//go:noinline
func params(x [2]*item, i, k int) (r int) {
	defer func() {
		recover()
		deep(200)
		fill(i)
	}()
	r = use(x[k&1])
	for {
		r += use(x[r&1])
		if r >= i {
			panic("stop")
		}
	}
}

func check(i int) {
	live.Churn()
	for j, s := range kept {
		for k, p := range s {
			live.Check(p.v == i+j+k, "element")
		}
	}
	kept = nil
}

func round(i int) {
	if i%100 != 0 {
		return
	}
	done := make(chan bool)
	go func() {
		deep(20)
		locals(i, i/100)
		check(i)
		done <- true
	}()
	<-done
	go func() {
		deep(20)
		y, z := item{v: i}, item{v: i + 1}
		params([2]*item{&y, &z}, i, i/100)
		check(i)
		done <- true
	}()
	<-done
}

func main() { live.Open("rv_recover", "claims of frames that a panic goes through", round) }
