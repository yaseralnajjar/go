// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

type OwnershipTestStringMap = ownershipStringMap

var OwnershipStringMapAdd = ownershipStringMapAdd
var OwnershipStringMapLoad = ownershipStringMapLoad
var OwnershipStringMapStore = ownershipStringMapStore
var OwnershipStringMapDelete = ownershipStringMapDelete
var OwnershipStringMapClear = ownershipStringMapClear
var OwnershipStringHash = ownershipStringHash

func (m *ownershipStringMap) Snapshot() (uintptr, uintptr, bool) {
	return m.used, m.capacity, m.base != nil
}

// Give an entry the search key's full hash. The caller selects two
// different strings from the same bucket so the probe path stays valid.
func (m *ownershipStringMap) ForceCollision(from, to string) {
	m.entry(m.find(from, ownershipStringHash(from))).hash = ownershipStringHash(to)
}
