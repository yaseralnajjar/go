// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc && goownership.heap && goownership.claims

package maps

import (
	"internal/abi"
	"internal/goarch"
	"unsafe"
)

// ownfamilies reports whether the storage of a map can be in a family of objects. See
// runtime/ownfamily.go.
//
// The groups can be a container, whose family is that of an element. A map belongs to its
// directory, that to a table, and a table to its groups.
const ownfamilies = true

const (
	mapPaths   = 1 << (unsafe.Offsetof(Map{}.dirPtr) / goarch.PtrSize)
	tablePaths = 1 << ((unsafe.Offsetof(table{}.groups) + unsafe.Offsetof(groupsReference{}.data)) / goarch.PtrSize)
)

// join says which words of the new map or table at p are paths. typ is the type of the map.
//
//go:linkname join runtime.ownjoinmap
func join(typ *abi.MapType, p unsafe.Pointer, paths uintptr)

// joinDirectory does what is needed for a new directory of a map that is going to have t.
//
//go:linkname joinDirectory runtime.ownjoindirectory
func joinDirectory(dir unsafe.Pointer, t *table)
