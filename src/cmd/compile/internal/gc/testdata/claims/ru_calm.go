// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Ru_calm has claims over operations that canUnwind does not know. No operation that it
// knows follows them, so the stores to the claim words go away.
package main

import (
	"bytes"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"syscall"
	"unsafe"

	lib "progs/ru_lib"
)

var sink int

//go:noinline
func loadNil(p *unsafe.Pointer, v int) bool {
	x := lib.New(v)
	x.V++
	q := atomic.LoadPointer(p)
	x.V++
	return q == nil
}

//go:noinline
func growBuilder(n, v int) {
	x := lib.New(v)
	x.V++
	var b strings.Builder
	b.Grow(n)
	x.V++
	sink = x.V
}

//go:noinline
func growPart(b *strings.Builder, n, v int) {
	x := lib.New(v)
	x.V++
	b.Grow(n)
	x.V++
	sink = x.V
}

//go:noinline
func repeat(n, v int) {
	x := lib.New(v)
	x.V++
	sink = len(strings.Repeat("ab", n))
	x.V++
}

//go:noinline
func join(s []string, v int) {
	x := lib.New(v)
	x.V++
	sink = len(strings.Join(s, ""))
	x.V++
}

//go:noinline
func readMapped(b []byte, v int) {
	x := lib.New(v)
	x.V++
	for _, c := range b {
		x.V += int(c)
	}
	sink = x.V
}

//go:noinline
func writeMapped(b []byte, v int) {
	x := lib.New(v)
	x.V++
	for i := range b {
		b[i] = byte(x.V)
	}
	sink = x.V
}

//go:noinline
func compareMapped(b []byte, s string, v int) {
	x := lib.New(v)
	x.V++
	if string(b) == s {
		x.V++
	}
	sink = x.V
}

//go:noinline
func copyMapped(dst, b []byte, v int) {
	x := lib.New(v)
	x.V++
	x.V += copy(dst, b)
	sink = x.V
}

//go:noinline
func indexMapped(b []byte, v int) {
	x := lib.New(v)
	x.V++
	x.V += bytes.IndexByte(b, 1)
	sink = x.V
}

func main() {
	debug.SetPanicOnFault(true)
	mapped, err := syscall.Mmap(-1, 0, 4096, syscall.PROT_NONE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		panic(err)
	}
	const huge = 1 << 60
	page := make([]byte, 4096)
	same := string(page)
	long := strings.Repeat("x", 1<<20)
	many := make([]string, 1<<16)
	for i := range many {
		many[i] = long
	}
	_ = many
	lib.Run("ru_calm", []lib.Case{
		{"LoadPointer(nil)", func(v int) bool { return lib.Panics(func() { loadNil(nil, v) }) }},
		{"Builder.Grow", func(v int) bool { return lib.Panics(func() { growBuilder(huge, v) }) }},
		{"Builder.Grow of an argument", func(v int) bool {
			var b strings.Builder
			return lib.Panics(func() { growPart(&b, huge, v) })
		}},
		{"strings.Repeat", func(v int) bool { return lib.Panics(func() { repeat(huge, v) }) }},
		{"mapped, load", func(v int) bool { return lib.Panics(func() { readMapped(mapped, v) }) }},
		{"mapped, store", func(v int) bool { return lib.Panics(func() { writeMapped(mapped, v) }) }},
		{"mapped, comparison", func(v int) bool { return lib.Panics(func() { compareMapped(mapped, same, v) }) }},
		{"mapped, copy", func(v int) bool { return lib.Panics(func() { copyMapped(page, mapped, v) }) }},
		{"mapped, IndexByte", func(v int) bool { return lib.Panics(func() { indexMapped(mapped, v) }) }},
	})
}
