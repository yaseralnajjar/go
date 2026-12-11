// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "internal/runtime/atomic"

var OwnershipAlloc = ownershipAlloc
var OwnershipFree = ownershipFree

func OwnershipPoolBits() (cells, pages uint64) {
	return atomic.Load64(&ownershipUsed), atomic.Load64(&ownershipPagesUsed)
}

func OwnershipTestStackSize() uintptr {
	s := getg().stack
	return s.hi - s.lo
}
