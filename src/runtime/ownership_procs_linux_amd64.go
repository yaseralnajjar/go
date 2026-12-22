// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

// Use the same maximum CPU number as getCPUCount. The scheduler starts
// on g0 before split stacks are available. Keep the kernel output buffer
// out of its call chain. Only the startup thread ever uses this storage.
var ownershipAffinity [64 * 1024 / 8]byte

// The scheduler itself runs the first G. The remaining budget limits
// simultaneous computation, independent of threads blocked in syscalls.
//
//go:nosplit
//go:noinline
func ownershipComputeLimit(envp **byte) uint {
	if n := ownershipMaxProcs(envp); n != 0 {
		return min(n, ownershipComputeCeiling) - 1
	}
	size := sched_getaffinity(0, unsafe.Sizeof(ownershipAffinity), &ownershipAffinity[0])
	if size <= 0 {
		return 0
	}
	var count uint
	for i, bits := range &ownershipAffinity {
		if i >= int(size) {
			break
		}
		for bits != 0 {
			count++
			if count == ownershipComputeCeiling {
				return ownershipComputeCeiling - 1
			}
			bits &= bits - 1
		}
	}
	return max(count, 1) - 1
}

// Read the first matching environment entry directly from the Linux
// argument block. The checked runtime starts without an environment
// slice. As in schedinit, only a positive base-ten int32 overrides the
// default. An invalid value must not allocate a parse error.
//
//go:nosplit
//go:noinline
func ownershipMaxProcs(envp **byte) uint {
	const key = "GOMAXPROCS="
	for ; *envp != nil; envp = (**byte)(add(unsafe.Pointer(envp), unsafe.Sizeof(*envp))) {
		p := unsafe.Pointer(*envp)
		i := 0
		for i < len(key) && *(*byte)(p) == key[i] {
			i++
			p = add(p, 1)
		}
		if i != len(key) {
			continue
		}
		if *(*byte)(p) == '+' {
			p = add(p, 1)
		}
		var n uint
		for *(*byte)(p) != 0 {
			d := *(*byte)(p) - '0'
			if d > 9 {
				return 0
			}
			n = 10*n + uint(d)
			if n > 1<<31-1 {
				return 0
			}
			p = add(p, 1)
		}
		return n
	}
	return 0
}
