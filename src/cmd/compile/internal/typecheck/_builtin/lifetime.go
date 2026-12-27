// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file describes the runtime functions that only code compiled with
// -d=lowerlifetime=2 calls. The runtime has them with the build tags
// goownership.nogc and goownership.heap.

//go:build ignore

package runtime

import "unsafe"

func ownhand(mask uint64, pc uintptr)
func ownnewproc(fn unsafe.Pointer)
func ownrelease(p unsafe.Pointer)
func ownreleasemap(mapType *byte, m unsafe.Pointer)
func ownreleaseany(x interface{})
func ownsame(p, q unsafe.Pointer) bool
func owntaken(pc uintptr) (mask uint64)
