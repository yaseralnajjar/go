// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !goownership.nogc

package runtime

import (
	"internal/runtime/atomic"
	"unsafe"
)

// nogc reports whether the runtime is built without a garbage collector.
// See nogc.go.
const nogc = false

// Because nogc is false, none of these functions should be called. They have
// no body, so that a call without a check of nogc fails to link, and so that
// they do not add anything to an ordinary runtime.

func trim()
func trimDue(now int64) bool
func trimWait(now int64) int64
func newrecord(size uintptr) unsafe.Pointer
func freerecord(p unsafe.Pointer, size uintptr)
func takeRecords(pp *p)
func newmrecord() *m
func newgrecord() *g
func recyclem(mp *m)
func recycleg(gpp **g)

// NumCgoCall returns the number of cgo calls made by the current process.
//
// It is here because it can be inlined into other packages. A check of nogc in
// it would change what they import from an ordinary runtime.
func NumCgoCall() int64 {
	var n = int64(atomic.Load64(&ncgocall))
	for mp := (*m)(atomic.Loadp(unsafe.Pointer(&allm))); mp != nil; mp = mp.alllink {
		n += int64(mp.ncgocall)
	}
	return n
}
