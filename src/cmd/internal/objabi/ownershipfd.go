// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package objabi

// OwnershipFD identifies one synchronous descriptor operation. Its
// public Go result ends in error. The compiler checks the argument types
// and the linker checks the private calls from the wrapper to the kernel.
type OwnershipFD struct {
	Name   string // declaration in syscall
	Op     string // runtime symbol stem
	Params int
	Result OwnershipFDResult
}

type OwnershipFDResult uint8

const (
	FDStatus OwnershipFDResult = iota // error only
	FDInt                             // count, descriptor or option value
	FDPair                            // two descriptors, returned together
)

// Keep this list closed. In particular there is no indirect syscall
// entry that accepts an operation number or an address from user code.
var OwnershipFDs = [...]OwnershipFD{
	{"Read", "Read", 2, FDInt},
	{"Write", "Write", 2, FDInt},
	{"Pread", "Pread", 3, FDInt},
	{"Pwrite", "Pwrite", 3, FDInt},
	{"Openat", "Open", 4, FDInt},
	{"Close", "Close", 1, FDStatus},
	{"Fstat", "Fstat", 2, FDStatus},
	{"Dup", "Dup", 1, FDInt},
	{"Dup2", "Dup2", 2, FDStatus},
	{"Dup3", "Dup3", 3, FDStatus},
	{"socket", "Socket", 3, FDInt},
	{"Socketpair", "Socketpair", 3, FDPair},
	{"Listen", "Listen", 2, FDStatus},
	{"Select", "Select", 5, FDInt},
	{"SetsockoptTimeval", "SetsockoptTimeval", 4, FDStatus},
	{"Shutdown", "Shutdown", 2, FDStatus},
	{"GetsockoptInt", "GetsockoptInt", 3, FDInt},
	{"SetsockoptInt", "SetsockoptInt", 4, FDStatus},
}
