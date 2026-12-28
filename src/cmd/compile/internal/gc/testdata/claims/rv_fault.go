// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_fault is like rv_recover, but the panics come from a nil pointer, from
// functions that the function calls, and from operations of the runtime that
// usually come back.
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

//go:noinline
func stop(i int) {
	if i >= 0 {
		panic("stop")
	}
}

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
func fault(i, k, how int, none *item, m map[int]int, c chan int, e any) (r int) {
	defer func() {
		live.Check(recover() != nil, "recover")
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
	switch how {
	case 0:
		r += none.v
	case 1:
		stop(i)
	case 2:
		m[1] = 2
	case 3:
		close(c)
	case 4:
		r += e.(interface{ get() int }).get()
	}
	return r
}

func round(i int) {
	if i%100 != 0 {
		return
	}
	for how := range 5 {
		done := make(chan bool)
		go func() {
			deep(20)
			fault(i, i/100, how, nil, nil, nil, i)
			live.Churn()
			for j, s := range kept {
				for k, p := range s {
					live.Check(p.v == i+j+k, "element")
				}
			}
			kept = nil
			done <- true
		}()
		<-done
	}
}

func main() { live.Open("rv_fault", "claims of frames that a panic goes through", round) }
