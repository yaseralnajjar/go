// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file is compiled by TestOwners. A system call gets addresses as numbers. It
// has the storage only until it returns.
package x

import "unsafe"

//go:uintptrkeepalive
//go:nosplit
//go:noinline
func system(trap, a, b uintptr) uintptr { return trap }

func assembled(a uintptr) uintptr

func open(name string) uintptr {
	p := []byte(name) // want "conversion: unique; released at exit"
	return system(1, uintptr(unsafe.Pointer(&p[0])), 0)
}

func openAssembled(name string) uintptr {
	p := []byte(name) // want "conversion: unique; released at exit"
	return assembled(uintptr(unsafe.Pointer(&p[0])))
}

func openAll(names []string) (n uintptr) {
	for _, name := range names {
		p := []byte(name) // want "conversion: unique; released at"
		n += system(1, uintptr(unsafe.Pointer(&p[0])), uintptr(len(p)))
	}
	return n
}

// The system may write to the storage, and may copy a pointer from one operand to
// another.
func vectors(name string) uintptr {
	p := []byte(name)     // want "conversion: shared: used with package unsafe"
	v := &[1]*byte{&p[0]} // want "composite literal: shared: used with package unsafe"
	n := new(int)         // want "new: unique; released at exit"
	return system(1, uintptr(unsafe.Pointer(v)), uintptr(unsafe.Pointer(n))) + uintptr(*n)
}

// Here the number lives on, so nothing says how long the storage is in use.

func openLater(name string) uintptr {
	p := []byte(name) // want "conversion: shared: converted to an integer"
	p[0] = '/'        // so that p has storage of its own
	x := uintptr(unsafe.Pointer(&p[0]))
	return system(1, x, 0)
}

func openTwice(name string) (uintptr, uintptr) {
	p := []byte(name) // want "conversion: shared: converted to an integer"
	x := uintptr(unsafe.Pointer(&p[0]))
	return system(1, uintptr(unsafe.Pointer(&p[0])), 0), x
}

// These functions can give the address back, or make a pointer from it.

func assembledPointer(a uintptr) unsafe.Pointer

func openPointer(name string) byte {
	p := []byte(name)                                                 // want "conversion: shared: converted to an integer"
	return *(*byte)(assembledPointer(uintptr(unsafe.Pointer(&p[0])))) // want "call result: not analyzed"
}

func assembledStore(to *unsafe.Pointer, a uintptr)

func openStore(name string) byte {
	var q unsafe.Pointer // want "variable: shared"
	p := []byte(name)    // want "conversion: shared: .*converted to an integer"
	assembledStore(&q, uintptr(unsafe.Pointer(&p[0])))
	return *(*byte)(q)
}

// This is not in assembly, and nothing says where it is.
func pushed(a uintptr) uintptr

func openPushed(name string) uintptr {
	p := []byte(name) // want "conversion: shared: converted to an integer"
	return pushed(uintptr(unsafe.Pointer(&p[0])))
}

//go:linkname pulled other.pulled
func pulled(a uintptr) uintptr

func openPulled(name string) uintptr {
	p := []byte(name) // want "conversion: shared: converted to an integer"
	return pulled(uintptr(unsafe.Pointer(&p[0])))
}

var last unsafe.Pointer

//go:uintptrescapes
//go:noinline
func escapes(a uintptr) { last = unsafe.Pointer(a) }

func openEscapes(name string) {
	p := []byte(name) // want "conversion: shared: converted to an integer"
	escapes(uintptr(unsafe.Pointer(&p[0])))
}

// Nothing says which function this calls.
func openUnknown(name string, f func(uintptr)) {
	p := []byte(name) // want "conversion: shared: converted to an integer"
	p[0] = '/'
	f(uintptr(unsafe.Pointer(&p[0])))
}
