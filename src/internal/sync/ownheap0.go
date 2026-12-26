// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !goownership.nogc || !goownership.heap

package sync

// ownheap is false if a collector frees the memory, or nobody does.
const ownheap = false

const (
	mutexHandoff = mutexStarving
	ownMutexBits = 0
)
