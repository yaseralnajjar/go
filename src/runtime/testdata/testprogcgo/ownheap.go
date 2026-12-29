// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc && goownership.heap

package main

// static void ownHeapCall(void *p) {}
import "C"

import (
	"fmt"
	"unsafe"
)

func init() {
	register("OwnHeapCgo", OwnHeapCgo)
}

var ownHeapObject *[2]int

// OwnHeapCgo passes C an object of which cgo does not know the type.
func OwnHeapCgo() {
	ownHeapObject = new([2]int)
	C.ownHeapCall(unsafe.Pointer(ownHeapObject))
	fmt.Println("OK")
}
