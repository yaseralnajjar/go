// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

type OwnershipTestIntMap = ownershipIntMap

var OwnershipIntMapStore = ownershipIntMapStore
var OwnershipIntMapLoad = ownershipIntMapLoad
var OwnershipIntMapDelete = ownershipIntMapDelete
var OwnershipIntMapClear = ownershipIntMapClear

// Return a copy of the initialized slots. The caller can inspect a malformed
// index without following it into runtime memory.
func (m *ownershipIntMap) Snapshot() (length, capacity, root, free uintptr, nodes [][3]uint64) {
	if m.capacity <= ownershipMapSmall {
		return m.used, m.capacity, 0, 0, nil
	}
	t := (*ownershipMapTree)(unsafe.Pointer(m.base))
	if t.next == 0 || t.next > 2*m.capacity {
		panic("invalid ownership map high-water mark")
	}
	nodes = make([][3]uint64, t.next)
	for i := uintptr(1); i < t.next; i++ {
		n := t.node(i)
		nodes[i] = [3]uint64{uint64(n.lo), uint64(n.hi), n.mask}
	}
	return m.used, m.capacity, t.root, t.free, nodes
}
