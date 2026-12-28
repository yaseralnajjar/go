// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Ru_leaks counts what panics leave behind where the claim words and the runtime may
// not know of a claim.
package main

import (
	"bytes"
	"runtime"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"syscall"
	"unsafe"

	lib "progs/ru_lib"
)

type item = lib.Item

// Deferred functions that panic while deferreturn runs them, so in an ordinary return.

//go:noinline
func returnPanics(v, n int) (sum int) {
	defer func() { recover() }()
	for i := range n {
		p := lib.New(i)
		defer func() {
			sum += lib.Use(p)
			if i == 0 {
				lib.Fail(v)
			}
		}()
	}
	return 1
}

//go:noinline
func returnPanicsOut(v, n int) (sum int) {
	for i := range n {
		p := lib.New(i)
		defer func() {
			sum += lib.Use(p)
			if i == 0 {
				lib.Fail(v)
			}
		}()
	}
	return 1
}

//go:noinline
func returnExits(v, n int) (sum int) {
	for i := range n {
		p := lib.New(i)
		defer func() {
			sum += lib.Use(p)
			if i == 0 && v >= 0 {
				runtime.Goexit()
			}
		}()
	}
	return 1
}

// One deferred call that is not in a loop, but conditional and with many returns, so
// that it is not open-coded.
//
//go:noinline
func returnPanicsStack(v int, f func()) (n int) {
	defer f()
	defer f()
	defer f()
	defer f()
	defer f()
	defer f()
	defer f()
	defer f()
	defer f()
	return v
}

func numbers(yield func(*item) bool) {
	for i := range 4 {
		if !yield(lib.New(i)) {
			return
		}
	}
}

//go:noinline
func returnPanicsRange(v int) (sum int) {
	for p := range numbers {
		defer func() {
			sum += lib.Use(p)
			if p.V == 1 {
				lib.Fail(v)
			}
		}()
	}
	return 1
}

// Atomic operations on nil.

//go:noinline
func storeNil(p *unsafe.Pointer, v int) { atomic.StorePointer(p, unsafe.Pointer(lib.New(v))) }

//go:noinline
func swapNil(p *unsafe.Pointer, v int) int {
	x := lib.New(v)
	atomic.SwapPointer(p, unsafe.Pointer(x))
	return lib.Use(x)
}

//go:noinline
func casNil(p *unsafe.Pointer, v int) int {
	x := lib.New(v)
	atomic.CompareAndSwapPointer(p, nil, unsafe.Pointer(x))
	return lib.Use(x)
}

//go:noinline
func storeNilTyped(p *atomic.Pointer[item], v int) { p.Store(lib.New(v)) }

//go:noinline
func loadNil(p *unsafe.Pointer, v int) bool {
	x := lib.New(v)
	q := atomic.LoadPointer(p)
	x.V++
	return q == unsafe.Pointer(x)
}

//go:noinline
func valueNil(p *atomic.Value, v int) int {
	x := lib.New(v)
	p.Store(x)
	return lib.Use(x)
}

// Sizes.

//go:noinline
func growBuilder(n, v int) int {
	x := lib.New(v)
	var b strings.Builder
	b.Grow(n)
	x.V++
	return x.V + b.Cap()
}

//go:noinline
func repeat(n, v int) int {
	x := lib.New(v)
	s := strings.Repeat("ab", n)
	x.V++
	return x.V + len(s)
}

//go:noinline
func repeatBytes(n, v int) int {
	x := lib.New(v)
	s := bytes.Repeat([]byte("ab"), n)
	x.V++
	return x.V + len(s)
}

//go:noinline
func callNil(f func(*item, *item) int, v int) int {
	x := lib.New(v)
	n := lib.Use(x)
	return n + f(lib.New(n), lib.New(v))
}

// Faults in mapped memory.

var mapped []byte

//go:noinline
func readMapped(b []byte, v int) int {
	x := lib.New(v)
	for _, c := range b {
		x.V += int(c)
	}
	x.V++
	return x.V
}

//go:noinline
func compareMapped(b []byte, s string, v int) bool {
	x := lib.New(v)
	ok := string(b) == s
	x.V++
	return ok && x.V == v
}

//go:noinline
func copyMapped(dst, b []byte, v int) int {
	x := lib.New(v)
	n := copy(dst, b)
	x.V++
	return n + x.V
}

//go:noinline
func indexMapped(b []byte, v int) int {
	x := lib.New(v)
	n := bytes.IndexByte(b, 1)
	x.V++
	return n + x.V
}

// There is no case for string(b), since runtime.slicebytetostring loses the new
// string if b faults: the runtime itself has no claim words.

func main() {
	debug.SetPanicOnFault(true)
	var err error
	mapped, err = syscall.Mmap(-1, 0, 4096, syscall.PROT_NONE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		panic(err)
	}
	const huge = 1 << 60
	page := make([]byte, 4096)
	same := string(page)
	lib.Run("ru_leaks", []lib.Case{
		{"nothing", func(v int) bool { return lib.Panics(func() { lib.Fail(v) }) }},
		{"deferreturn, recovered in the frame", func(v int) bool { return returnPanics(v, 1) == 1 }},
		{"deferreturn, two calls", func(v int) bool { return returnPanics(v, 2) == 2 }},
		{"deferreturn, recovered in the caller", func(v int) bool { return lib.Panics(func() { returnPanicsOut(v, 1) }) }},
		{"deferreturn, Goexit", func(v int) bool { lib.Go(func() { returnExits(v, 2) }); return true }},
		{"deferreturn, records in the frame", func(v int) bool {
			p := lib.New(v)
			return lib.Panics(func() { returnPanicsStack(v, func() { lib.Fail(lib.Use(p)) }) })
		}},
		{"deferreturn, range over a function", func(v int) bool { return lib.Panics(func() { returnPanicsRange(v) }) }},
		{"deferreturn, no panic", func(v int) bool { return returnPanics(-1, 3) == 4 }},
		{"StorePointer(nil)", func(v int) bool { return lib.Panics(func() { storeNil(nil, v) }) }},
		{"SwapPointer(nil)", func(v int) bool { return lib.Panics(func() { swapNil(nil, v) }) }},
		{"CompareAndSwapPointer(nil)", func(v int) bool { return lib.Panics(func() { casNil(nil, v) }) }},
		{"Pointer.Store", func(v int) bool { return lib.Panics(func() { storeNilTyped(nil, v) }) }},
		{"LoadPointer(nil)", func(v int) bool { return lib.Panics(func() { loadNil(nil, v) }) }},
		{"Value.Store", func(v int) bool { return lib.Panics(func() { valueNil(nil, v) }) }},
		{"Builder.Grow", func(v int) bool { return lib.Panics(func() { growBuilder(huge, v) }) }},
		{"strings.Repeat", func(v int) bool { return lib.Panics(func() { repeat(huge, v) }) }},
		{"bytes.Repeat", func(v int) bool { return lib.Panics(func() { repeatBytes(huge, v) }) }},
		{"call of nil", func(v int) bool { return lib.Panics(func() { callNil(nil, v) }) }},
		{"mapped, load", func(v int) bool { return lib.Panics(func() { readMapped(mapped, v) }) }},
		{"mapped, comparison", func(v int) bool { return lib.Panics(func() { compareMapped(mapped, same, v) }) }},
		{"mapped, copy", func(v int) bool { return lib.Panics(func() { copyMapped(page, mapped, v) }) }},
		{"mapped, IndexByte", func(v int) bool { return lib.Panics(func() { indexMapped(mapped, v) }) }},
	})
}
