// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file is compiled by TestOwners. It calculates with addresses.
package x

import "unsafe"

var (
	number  uintptr
	pointer unsafe.Pointer
)

//go:noinline
func useNumber(x uintptr) { number = x }

// The result of a calculation refers to the storage whose address it uses.

func add(p unsafe.Pointer, x uintptr) unsafe.Pointer { return unsafe.Pointer(uintptr(p) + x) }

func hide(p unsafe.Pointer) unsafe.Pointer {
	x := uintptr(p)
	return unsafe.Pointer(x ^ 0)
}

func added(n uintptr) int {
	p := new([4]int) // want "new: unique; released at exit"
	return *(*int)(add(unsafe.Pointer(p), n&3*8))
}

func hidden() string {
	p := new(string) // want "new: unique; released at exit"
	return *(*string)(hide(unsafe.Pointer(p)))
}

func rounded() int {
	p := new([4]int) // want "new: unique; released at exit"
	x := (uintptr(unsafe.Pointer(p)) + 15) &^ 15
	return *(*int)(unsafe.Pointer(x))
}

func returned() *int {
	p := new([4]int) // want "new: unique; released at exit, returned to the caller"
	return (*int)(add(unsafe.Pointer(p), 8))
}

// The storage stays in use after its owner has another value.
func inUse() int {
	p := new([4]int) // want "new: bounded: in use when its owner ends"
	x := uintptr(unsafe.Pointer(p))
	p = nil
	return *(*int)(unsafe.Pointer(x + 8))
}

func rounds(n int) (sum int) {
	for range n {
		p := new([4]int) // want "new: unique; released at"
		x := uintptr(unsafe.Pointer(p))
		sum += *(*int)(unsafe.Pointer(x + 8))
	}
	return sum
}

// Looking at an address does not give it to anyone.

func compared(q *int) bool {
	p := new([4]int) // want "new: unique; released at exit"
	return uintptr(unsafe.Pointer(p)) <= uintptr(unsafe.Pointer(q))+8 && uintptr(unsafe.Pointer(p))%8 == 0
}

func comparedLater(q *int) bool {
	p := new([4]int) // want "new: unique; released at exit"
	x := uintptr(unsafe.Pointer(p))
	y := uintptr(unsafe.Pointer(q))
	return x < 4096 || x < y
}

// An assignment to several variables is not followed.
func comparedPair(q *int) bool {
	p := new([4]int) // want "new: shared: converted to an integer"
	x, y := uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(q))
	return x < y
}

// All other uses do.

func called() {
	p := new(int) // want "new: shared: converted to an integer"
	x := uintptr(unsafe.Pointer(p))
	useNumber(x)
}

func calledAndCompared() bool {
	p := new(int) // want "new: shared: converted to an integer"
	x := uintptr(unsafe.Pointer(p))
	small := x < 4096
	useNumber(x + 1)
	return small
}

func stored() {
	p := new(int) // want "new: shared: converted to an integer"
	x := uintptr(unsafe.Pointer(p))
	number = x
}

func passedOn() uintptr {
	p := new(int) // want "new: shared: converted to an integer"
	x := uintptr(unsafe.Pointer(p))
	y := x + 1
	return y
}

func copied() int {
	p := new([4]int) // want "new: unique; released at exit"
	x := uintptr(unsafe.Pointer(p))
	y := x + 8
	return *(*int)(unsafe.Pointer(y))
}

func assignedTwice(b bool) int {
	p, q := new(int), new(int) // want "new: shared: converted to an integer" "new: shared: converted to an integer"
	x := uintptr(unsafe.Pointer(p))
	if b {
		x = uintptr(unsafe.Pointer(q))
	}
	return *(*int)(unsafe.Pointer(x))
}

func increased() int {
	p := new([4]int) // want "new: shared: converted to an integer"
	x := uintptr(unsafe.Pointer(p))
	x += 8
	return *(*int)(unsafe.Pointer(x))
}

func switched(q uintptr) bool {
	p := new(int) // want "new: shared: converted to an integer"
	x := uintptr(unsafe.Pointer(p))
	switch x {
	case q:
		return true
	}
	return false
}

func inStruct() struct{ n uintptr } {
	p := new(int) // want "new: shared: converted to an integer"
	x := uintptr(unsafe.Pointer(p))
	return struct{ n uintptr }{x}
}

func captured() func() int {
	p := new(int) // want "new: shared: converted to an integer"
	x := uintptr(unsafe.Pointer(p))
	return func() int { return *(*int)(unsafe.Pointer(x)) } // want "closure: "
}

func capturedInFrame() int {
	p := new(int) // want "new: shared: converted to an integer"
	x := uintptr(unsafe.Pointer(p))
	f := func() int { return *(*int)(unsafe.Pointer(x)) } // want "closure: "
	return f()
}

func otherType() int {
	p := new(int) // want "new: shared: converted to an integer"
	x := uint64(uintptr(unsafe.Pointer(p)))
	return *(*int)(unsafe.Pointer(uintptr(x)))
}

// Only an address that the calculation reveals can be another one.

func either(p, q *string, link uintptr) {
	s := new(int) // want "new: shared: stored in a package-level variable"
	*(**int)(unsafe.Pointer(uintptr(unsafe.Pointer(p)) ^ link)) = s
}

func difference(b bool) int {
	p, q := new([4]int), new([4]int) // want "new: unique; released at exit" "new: unique; released at exit"
	d := uintptr(unsafe.Pointer(q)) - uintptr(unsafe.Pointer(p))
	return *(*int)(unsafe.Pointer(uintptr(unsafe.Pointer(p)) + d))
}
