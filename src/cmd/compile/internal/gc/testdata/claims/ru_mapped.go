// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Ru_mapped recovers from faults in mapped memory, as debug.SetPanicOnFault allows. A
// load that is no nil check faults there.
package main

import (
	"fmt"
	"runtime/debug"
	"syscall"

	lib "progs/ru_lib"
)

// stale: the word of x is not cleared, since the next claim gets it, and nothing in
// between is an operation that can panic according to canUnwind.
//
//go:noinline
func stale(b []byte, v int) int {
	x := lib.New(v)
	n := lib.Use(x)
	for _, c := range b {
		n += int(c)
	}
	y := &lib.Item{V: n}
	keep(&y)
	return n + lib.Use(y)
}

//go:noinline
func stale2(b []byte, v int) int {
	x := lib.New(v)
	n := lib.Use(x)
	for _, c := range b {
		n += int(c)
	}
	s := string(rune(n + 1000))
	return n + len(twice(s))
}

//go:noinline
func twice(s string) string { return s + s }

//go:noinline
func keep(p **lib.Item) {}

func main() {
	debug.SetPanicOnFault(true)
	b, err := syscall.Mmap(-1, 0, 4096, syscall.PROT_NONE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		panic(err)
	}
	fmt.Println(stale(make([]byte, 10), 1), stale2(make([]byte, 10), 1))
	for i := range 100 {
		if !lib.Panics(func() { stale(b, i) }) {
			panic("no panic")
		}
	}
	fmt.Println("ru_mapped: first ok")
	for i := range 100 {
		if !lib.Panics(func() { stale2(b, i) }) {
			panic("no panic")
		}
	}
	fmt.Println("ru_mapped: ok")
}
