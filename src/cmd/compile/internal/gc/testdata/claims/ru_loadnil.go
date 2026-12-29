// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Ru_loadnil recovers from atomic.LoadPointer(nil). The compiler calls
// runtime.ownloadptr for that, which claimwords.go takes for a function that does not
// panic (runtime.own*).
package main

import (
	"fmt"
	"sync/atomic"
	"unsafe"

	lib "progs/ru_lib"
)

// stale gives up the claim on x before the load, and the word of x is for the result
// of the load after it. So nothing clears the word in between.
//
//go:noinline
func stale(p *unsafe.Pointer, v int) int {
	x := lib.New(v)
	n := lib.Use(x)
	q := (*lib.Item)(atomic.LoadPointer(p))
	return n + lib.Use(q)
}

func main() {
	good := unsafe.Pointer(lib.New(1))
	fmt.Println(stale(&good, 1))
	for i := range 100 {
		if !lib.Panics(func() { stale(nil, i) }) {
			panic("no panic")
		}
	}
	fmt.Println("ru_loadnil: ok")
}
