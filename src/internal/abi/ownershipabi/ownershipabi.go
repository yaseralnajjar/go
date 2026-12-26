// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package ownershipabi defines the contract between the ownership compiler,
// linker and checked runtime.
package ownershipabi

import "internal/abi"

// The linker rounds each trampoline's maximum call chain up to a page.
// MaxStackSize bounds the unguarded call chain between checks. Recursive
// stacks can grow in place up to MaxStackGrowth. The inaccessible guard
// below their reservation covers the entire unguarded call chain.
const (
	StackSize       = 16 << 10
	StackPageSize   = 4 << 10
	StackClearAlign = 64 // clear whole cache lines at the top of a reused stack
	MaxStackSize    = 8 << 20
	MinStackGrowth  = 1 << 20 // smallest reservation for a recursive stack
	MaxStackGrowth  = 1 << 30
)

// Checked user goroutines never run system-stack functions. Their
// second guard holds the lowest SP that covers one more recursive step.
// The runtime checks this offset against the native g layout.
const RecursiveGuardOffset = 3 * 8 // linux/amd64

// Independent WaitGroup tasks reuse the inline worker slots in batches.
// Direct spawns have dense physical IDs and can grow beyond those slots.
// Keep room for main in the signed 32-bit native queue count.
// Channel IDs are independent of these reusable slots. The compiler
// assigns one dense ID per shared handle, including joins. Counts must
// be representable as an int even when cross-compiling on a 32-bit host.
const (
	InlineWorkers = 64 // inline storage and independent batch size
	MaxWorkerID   = 1<<31 - 2
	// Low bits identify the original launch record. High bits
	// select a child target, with zero reserved for a direct launch.
	ChildOffset       = 1 << 31
	MaxWorkerEntry    = (MaxWorkerID-1)*ChildOffset + MaxWorkerID
	MaxWorkerChannels = 7 // three object flag bits
	MaxChannels       = 1<<31 - 1
	InlineChannels    = 4
	InlineBuffered    = 256
	MaxSelectCases    = 64 // one bit per case in a readiness mask
)

// The linker records which scheduler operations survive dead code
// elimination. The runtime owns all byte sizes and alignment decisions.
const (
	WorkerSelect uintptr = 1 << iota // channel select
	WorkerMasks                      // descriptor select
	WorkerEpoll                      // epoll wait
	WorkerAll    = WorkerSelect | WorkerMasks | WorkerEpoll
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

// SliceMessage distinguishes owned slice descriptors from fixed-size
// payloads. A channel stores SliceMessage plus its element width. The
// tag lies above the maximum allocation size on the checked target.
const SliceMessage = 1 << 62
