// Copyright 2011 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package atomic provides integer operations implemented directly by the
// compiler. The 64-bit declarations are shared with ordinary doc_64.go.
// Keep these signatures in sync with doc.go.
package atomic

//go:noescape
func SwapInt32(addr *int32, new int32) (old int32)

//go:noescape
func SwapUint32(addr *uint32, new uint32) (old uint32)

//go:noescape
func SwapUintptr(addr *uintptr, new uintptr) (old uintptr)

//go:noescape
func CompareAndSwapInt32(addr *int32, old, new int32) (swapped bool)

//go:noescape
func CompareAndSwapUint32(addr *uint32, old, new uint32) (swapped bool)

//go:noescape
func CompareAndSwapUintptr(addr *uintptr, old, new uintptr) (swapped bool)

//go:noescape
func AddInt32(addr *int32, delta int32) (new int32)

//go:noescape
func AddUint32(addr *uint32, delta uint32) (new uint32)

//go:noescape
func AddUintptr(addr *uintptr, delta uintptr) (new uintptr)

//go:noescape
func AndInt32(addr *int32, mask int32) (old int32)

//go:noescape
func AndUint32(addr *uint32, mask uint32) (old uint32)

//go:noescape
func AndUintptr(addr *uintptr, mask uintptr) (old uintptr)

//go:noescape
func OrInt32(addr *int32, mask int32) (old int32)

//go:noescape
func OrUint32(addr *uint32, mask uint32) (old uint32)

//go:noescape
func OrUintptr(addr *uintptr, mask uintptr) (old uintptr)

//go:noescape
func LoadInt32(addr *int32) (val int32)

//go:noescape
func LoadUint32(addr *uint32) (val uint32)

//go:noescape
func LoadUintptr(addr *uintptr) (val uintptr)

//go:noescape
func StoreInt32(addr *int32, val int32)

//go:noescape
func StoreUint32(addr *uint32, val uint32)

//go:noescape
func StoreUintptr(addr *uintptr, val uintptr)
