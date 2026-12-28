// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !goownership.heap || goownership.claims

package maps

import (
	"internal/abi"
	"unsafe"
)

// ownheap is false if a garbage collector frees the memory of maps, or nobody
// does.
const ownheap = false

// Because ownheap is false, none of these functions is called. They have no
// body, so that a call fails to link, and so that they do not add anything to
// the package. The compiler only allows that with a directive.

//go:linkname newHeader
//go:linkname newTableHeader
//go:linkname newDirectory
//go:linkname groupReplaced
//go:linkname tableReplaced
//go:linkname replaceDirectory
//go:linkname keyMemory
//go:linkname elemMemory
//go:linkname dropKey
//go:linkname dropElem
//go:linkname dropEntries
//go:linkname clearSlots
//go:linkname mayReturn

func newHeader() *Map
func newTableHeader() *table
func newDirectory(n int) []*table
func groupReplaced(m *Map, g groupReference)
func tableReplaced(m *Map, t *table)
func replaceDirectory(m *Map, dir []*table)
func keyMemory(typ *abi.MapType, m *Map, key, slot unsafe.Pointer) unsafe.Pointer
func elemMemory(typ *abi.MapType, m *Map, slot unsafe.Pointer) unsafe.Pointer
func dropKey(m *Map, p unsafe.Pointer)
func dropElem(m *Map, p unsafe.Pointer)
func dropEntries(typ *abi.MapType, m *Map, t *table)
func clearSlots(typ *abi.MapType, g groupReference)
func mayReturn(it *Iter, key, found unsafe.Pointer) bool
