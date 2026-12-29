// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Lk_grown has a function that gives up the claims of its variables after it has
// recovered. One of them refers to the frame. The stack moves before the panic,
// when nothing but the exit code uses the variable any more.
package main

import (
	"fmt"
	"unsafe"

	"progs/live"
	"progs/lk_graph"
)

type item struct{ v, w int }

//go:noinline
func use(p *item) int { return p.v }

//go:noinline
func grow(n int) int {
	var pad [1024]byte
	pad[n&1023] = 1
	if n == 0 {
		return int(pad[1])
	}
	return grow(n-1) + int(pad[n&1023])
}

var kept [2000000]*item

// fill allocates until there is an object where x was.
//
//go:noinline
func fill() {
	for i := range kept {
		if i%512 == 0 && lk_graph.Alive(old) {
			break
		}
		kept[i] = &item{i, ^i}
	}
}

var (
	old   uintptr // where x was
	moved bool
	heap  bool // there is an object now
)

//go:noinline
func note(p *item) { old = uintptr(unsafe.Pointer(p)) }

//go:noinline
func check(p *item) {
	moved = old != uintptr(unsafe.Pointer(p))
	heap = lk_graph.Alive(old)
}

//go:noinline
func recovered(v int) {
	defer func() { recover() }()
	var x item
	x.v = v
	a := [4]*item{&x}
	if p := a[v&3]; p != nil && use(p) != v { // a variable index, so a is in memory
		return
	}
	note(&x)
	grow(200) // the old stack is free
	fill()    // and can be part of the heap now
	check(&x)
	panic("stop")
}

//go:noinline
func deep(v int) int { // so that the stack is not a small one
	var pad [44 << 10]byte
	pad[v&1023] = 1
	recovered(v)
	return int(pad[(v+1)&1023])
}

func main() {
	rounds, reused := 0, 0
	for i := range 20 {
		done := make(chan bool)
		go func() {
			deep(4 * i)
			done <- true
		}()
		<-done
		if !moved {
			// The last of the larger stacks can contain the first one and end where that did.
			continue
		}
		rounds++
		if heap {
			reused++
			live.Check(lk_graph.Alive(old), "object where the variable was")
		}
		live.Churn()
		for j, p := range kept {
			if p == nil {
				break
			}
			live.Check(p.v == j && p.w == ^j, "object that somebody still uses")
		}
		clear(kept[:])
	}
	live.Check(rounds >= 10, "the stack has not moved")
	fmt.Printf("lk_grown: ok, %d times an object where the stack was\n", reused)
}
