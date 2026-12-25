// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

// Only the generated test main can request a nonzero status. Main must
// still return through the scheduler and release its stack on failure.
type ownershipProcessState struct {
	argc     uintptr
	status   uint32
	nonblock uint32 // initial O_NONBLOCK bits for descriptors 0, 1 and 2
}

var ownershipProcess ownershipProcessState

//go:nosplit
//go:noinline
func ownershipTestArgs() bool {
	return ownershipProcess.argc != 1
}

//go:nosplit
//go:noinline
func ownershipTestFail() {
	ownershipProcess.status = 1
}
