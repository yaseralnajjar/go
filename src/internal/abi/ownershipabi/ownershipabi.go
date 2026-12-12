// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package ownershipabi defines the contract between the ownership compiler,
// linker and checked runtime.
package ownershipabi

import "internal/abi"

// StackSize is the usable space in a checked Linux/amd64 goroutine stack.
const StackSize = 16 << 10

// FuncFlagUnbounded marks a checked body without a worker progress bound.
// The linker removes this object-only bit before writing the runtime table.
const FuncFlagUnbounded abi.FuncFlag = abi.FuncFlagAsm << 1
