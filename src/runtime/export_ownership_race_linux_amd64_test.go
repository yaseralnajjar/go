// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership && race

package runtime

import "unsafe"

// Verify the hosted race harness can observe the complete payload of every
// pooled allocation. Both arrays are contiguous static data. Anonymous
// mappings have independent address and lifetime checks in the linker tests.
func init() {
	check := func(base unsafe.Pointer, size uintptr) {
		if !isvalidaddr(base) || !isvalidaddr(add(base, size-1)) {
			throw("ownership test pool outside race detector address range")
		}
	}
	check(unsafe.Pointer(&ownershipCells), unsafe.Sizeof(ownershipCells))
	check(unsafe.Pointer(&ownershipPages), unsafe.Sizeof(ownershipPages))
}
