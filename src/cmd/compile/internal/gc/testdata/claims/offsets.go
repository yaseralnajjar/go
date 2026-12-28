// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Offsets calculates pointers from the addresses of several objects. Each
// expression follows the rules of package unsafe: the address of an object
// becomes a pointer to it again in the same expression, and the rest is an
// offset. But the offset comes from the addresses of other objects.
package main

import (
	"reflect"
	"unsafe"

	"progs/live"
)

// The size of a buf is a power of two, so its address is a multiple of it.
type buf struct{ w [8]int }

const size = unsafe.Sizeof(buf{})

type holder struct{ base unsafe.Pointer }

var table [8]int

//go:noinline
func fresh(v int) *buf {
	b := new(buf)
	for i := range b.w {
		b.w[i] = v
	}
	return b
}

//go:noinline
func at(v, i int) unsafe.Pointer { return unsafe.Pointer(&fresh(v).w[i]) }

//go:noinline
func (h *holder) set(p unsafe.Pointer) { h.base = unsafe.Pointer(uintptr(p) &^ (size - 1)) }

// In or and add, the pointer goes round the loop. It moves to the same place in
// a new object each time.

//go:noinline
func or(h *holder, n int) (sum int) {
	first := fresh(1)
	p := unsafe.Pointer(&first.w[2])
	h.base = unsafe.Pointer(first)
	for i := range n {
		b := fresh(i + 2)
		p = unsafe.Pointer(uintptr(unsafe.Pointer(b)) | (uintptr(p) - uintptr(h.base)))
		h.set(p)
		live.Churn()
		sum = sum*10 + *(*int)(p)
	}
	return sum
}

//go:noinline
func add(h *holder, n int) (sum int) {
	first := fresh(1)
	p := unsafe.Pointer(&first.w[2])
	h.base = unsafe.Pointer(first)
	for i := range n {
		b := fresh(i + 2)
		p = unsafe.Pointer(uintptr(unsafe.Pointer(b)) + (uintptr(p) - uintptr(h.base)))
		h.set(p)
		live.Churn()
		sum = sum*10 + *(*int)(p)
	}
	return sum
}

// parameter has a claim on the object that gives the offset, but returns a
// pointer to the one of its caller.
//
//go:noinline
func parameter(to unsafe.Pointer) unsafe.Pointer {
	return unsafe.Pointer(uintptr(to)&^(size-1) + uintptr(at(3, 3))&(size-1))
}

//go:noinline
func global() unsafe.Pointer {
	return unsafe.Pointer(uintptr(unsafe.Pointer(&table)) + uintptr(at(3, 3))&(size-1))
}

// The argument of reflect.ValueOf has the only claim.

//go:noinline
func reflected(offset uintptr) unsafe.Pointer {
	return unsafe.Pointer(reflect.ValueOf(fresh(4)).Pointer() + offset)
}

//go:noinline
func rounded() unsafe.Pointer {
	return unsafe.Pointer(reflect.ValueOf((*int)(at(5, 2))).Pointer() &^ (size - 1))
}

//go:noinline
func header(offset uintptr) (s []int) {
	h := (*reflect.SliceHeader)(unsafe.Pointer(&s))
	h.Data = uintptr(unsafe.Pointer(fresh(6))) + offset
	h.Len, h.Cap = 7, 7
	return s
}

func value(p unsafe.Pointer) int {
	live.Churn()
	return *(*int)(p)
}

func round(int) {
	h := new(holder)
	live.Check(or(h, 4) == 2345, "or")
	live.Check(add(h, 4) == 2345, "add")
	h.base = nil

	b := fresh(2)
	live.Check(value(parameter(unsafe.Pointer(b))) == 2, "parameter")
	live.Check(value(unsafe.Pointer(b)) == 2, "object of the caller")
	table[3] = 9
	live.Check(value(global()) == 9, "global")

	word := unsafe.Sizeof(0)
	live.Check(value(reflected(word)) == 4, "reflected")
	live.Check(value(rounded()) == 5, "rounded")
	s := header(word)
	live.Check(value(unsafe.Pointer(&s[6])) == 6, "header")
}

func main() { live.Main("offsets", round) }
