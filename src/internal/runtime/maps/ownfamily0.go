// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !(goownership.nogc && goownership.heap && goownership.claims)

package maps

import (
	"internal/abi"
	"unsafe"
)

const (
	ownfamilies = false

	mapPaths   = 0
	tablePaths = 0
)

// Because ownfamilies is false, these are not called. See own0.go.

//go:linkname join
//go:linkname joinDirectory

func join(typ *abi.MapType, p unsafe.Pointer, paths uintptr)
func joinDirectory(dir unsafe.Pointer, t *table)
