// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import . "runtime"

// Test and measure ownalloc along with the allocator of ownership programs.
func init() {
	ownInvalidTests = append(ownInvalidTests, ownInvalidTest{
		"Current", func() { Ownfree(OwnershipAlloc(48), 48) }, "fatal error: ownfree: not an allocated object",
	})
	ownallocAPIs = append(ownallocAPIs, ownallocAPI{"OwnershipAlloc", OwnershipAlloc, OwnershipFree})
}
