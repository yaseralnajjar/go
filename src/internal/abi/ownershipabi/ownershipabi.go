// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package ownershipabi defines the contract between the ownership compiler,
// linker and checked runtime.
package ownershipabi

import "internal/abi"

// The linker rounds each trampoline's maximum call chain up to a page.
// The floor keeps small stacks uniform. The ceiling bounds the address
// space reserved for a single G, with an equal-size guard below it.
const (
	StackSize     = 16 << 10
	StackPageSize = 4 << 10
	MaxStackSize  = 1 << 20
)

// The cooperative scheduler uses the local P ring exclusively. Each live
// worker has a unique slot. Keep the fixed sizes powers of two so builds
// without optimization can index the fixed storage without a panic path.
const (
	MaxWorkers = 64
	// Three object flag bits describe leading parameters per worker.
	// A power-of-two table can cover disjoint arguments for a full
	// set of workers. Handles remain live across joins.
	MaxWorkerChannels = 7
	MaxChannels       = 8 * MaxWorkers
	InlineChannels    = 4
	InlineBuffered    = 256
	MaxSelectCases    = 64 // one bit per case in a readiness mask
)

// The checked linux/amd64 allocator uses the same 48-bit byte limit
// as runtime.maxAlloc. A shared channel stores one mailbox per slot.
// The runtime checks the actual mailbox size against this contract.
const (
	MailboxBytes = 24
	MaxBuffered  = (1 << 48) / MailboxBytes
)

// FuncFlagUnbounded marks a checked body without a worker progress bound.
// The linker removes this object-only bit before writing the runtime table.
const FuncFlagUnbounded abi.FuncFlag = abi.FuncFlagAsm << 1

// FuncFlagGlobal marks access to package state. The linker checks this
// across the entire worker call graph before discarding the proof bits.
const FuncFlagGlobal abi.FuncFlag = FuncFlagUnbounded << 1

// The upper bits encode the number of leading channel parameters in a
// checked object. Zero identifies a function with no shared handles.
const (
	WorkerChannelUnit = FuncFlagGlobal << 1
	WorkerChannelMask = MaxWorkerChannels * WorkerChannelUnit
)
