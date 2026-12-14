// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

type OwnershipTestIntMap = ownershipIntMap

var OwnershipIntMapCopy = ownershipIntMapCopy
var OwnershipIntMapStore = ownershipIntMapStore
var OwnershipIntMapLoad = ownershipIntMapLoad
var OwnershipIntMapNext = ownershipIntMapNext
var OwnershipIntMapDelete = ownershipIntMapDelete
var OwnershipIntMapClear = ownershipIntMapClear

// Return a copy of the initialized slots. The caller can inspect a malformed
// index without following it into runtime memory.
func (m *ownershipIntMap) Snapshot() (length, capacity uintptr, roots []uintptr, free uintptr, nodes [][3]uint64) {
	if m.capacity <= ownershipMapSmall {
		return m.used, m.capacity, nil, 0, nil
	}
	t := (*ownershipMapTree)(unsafe.Pointer(m.base))
	if t.capacity != m.capacity || t.next == 0 || t.next > 2*m.capacity {
		panic("invalid ownership map high-water mark")
	}
	roots = make([]uintptr, t.capacity)
	for i := range roots {
		roots[i] = *t.bucketAt(uintptr(i))
	}
	nodes = make([][3]uint64, t.next)
	for i := uintptr(1); i < t.next; i++ {
		n := t.node(i)
		nodes[i] = [3]uint64{uint64(n.lo), uint64(n.hi), n.mask}
	}
	return m.used, m.capacity, roots, t.free, nodes
}
