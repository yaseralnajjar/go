// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Ry_wait waits for a flag that the finalizer of an object sets, after the last use
// of this object, while it has a loan from a slot of it.
package main

import (
	"fmt"
	"os"
	"runtime"
	"sync/atomic"

	lib "progs/ry_lib"
)

const limit = 1_000_000_000

// list returns a list and the flag that says that its first node is gone.
//
//go:noinline
func list(i int) (*lib.Node, *atomic.Bool) {
	flag := new(atomic.Bool)
	n := lib.Chain(i, 2)
	runtime.SetFinalizer(n, func(*lib.Node) { flag.Store(true) })
	return n, flag
}

//go:noinline
func direct(i int) (int, int) {
	l, flag := list(i)
	p := l.Next
	n := 0
	for !flag.Load() && n < limit {
		n++
	}
	return n, p.V
}

//go:noinline
func wait(flag *atomic.Bool) int {
	n := 0
	for !flag.Load() && n < limit {
		n++
	}
	return n
}

//go:noinline
func inCall(i int) (int, int) {
	l, flag := list(i)
	p := l.Next
	n := wait(flag)
	return n, p.V
}

//go:noinline
func lent(i int) (int, int) {
	l, flag := list(i)
	p := lib.First(l)
	n := wait(flag)
	return n, p.V
}

func main() {
	failed := false
	for _, f := range []struct {
		name string
		f    func(int) (int, int)
	}{{"direct", direct}, {"in a call", inCall}, {"lent", lent}} {
		n, v := f.f(1)
		fmt.Printf("%s: %d rounds, value %d\n", f.name, n, v)
		failed = failed || n == limit
	}
	if failed {
		fmt.Println("ry_wait: FAIL: an object stays while the program waits, although nothing uses it")
		os.Exit(1)
	}
}
