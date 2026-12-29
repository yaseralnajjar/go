// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

type OwnershipTestPointerMap = ownershipPointerMap

var OwnershipIntPointerMapPin = ownershipIntPointerMapPin
var OwnershipStringPointerMapPin = ownershipStringPointerMapPin
var OwnershipIntPointerMapLoad = ownershipIntPointerMapLoad
var OwnershipIntPointerMapStore = ownershipIntPointerMapStore
var OwnershipIntPointerMapDelete = ownershipIntPointerMapDelete
var OwnershipIntPointerMapClear = ownershipIntPointerMapClear
var OwnershipStringPointerMapLoad = ownershipStringPointerMapLoad
var OwnershipStringPointerMapStore = ownershipStringPointerMapStore
var OwnershipStringPointerMapDelete = ownershipStringPointerMapDelete
var OwnershipStringPointerMapClear = ownershipStringPointerMapClear

func (m *ownershipPointerMap) Snapshot() (used, head uintptr, owners []unsafe.Pointer, links []uintptr) {
	owners = make([]unsafe.Pointer, m.limit+1)
	links = make([]uintptr, m.limit+1)
	for i := uintptr(1); i <= m.limit; i++ {
		s := m.slot(i)
		owners[i] = s.load()
		if s.owner == nil {
			links[i] = s.word
		}
	}
	return m.index.used, m.free, owners, links
}
