// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package objabi

import "strings"

// OwnershipFD identifies one synchronous descriptor operation. Its
// public Go result ends in error. The compiler checks the argument types
// and the linker checks the private calls from the wrapper to the kernel.
type OwnershipFD struct {
	Name   string // declaration in syscall
	Op     string // runtime symbol stem
	Params int
	Result OwnershipFDResult
	Borrow OwnershipFDBorrow
}

type OwnershipFDResult uint8

const (
	FDStatus OwnershipFDResult = iota // error only
	FDInt                             // count, descriptor or option value
	FDPair                            // two descriptors, returned together
)

// OwnershipFDBorrow describes access to the pointer and slice
// arguments of a synchronous kernel operation. They stay live until
// the caller resumes. Strings are immutable and passed separately.
type OwnershipFDBorrow uint8

const (
	FDNoBorrow OwnershipFDBorrow = iota
	FDReadOnly
	FDWritable
)

// OwnershipFDWrapper accepts an unqualified runtime symbol name.
// Callers must verify the package identity before using its effects.
func OwnershipFDWrapper(name string) *OwnershipFD {
	op, ok := strings.CutPrefix(name, "ownership")
	if !ok {
		return nil
	}
	op, ok = strings.CutSuffix(op, "FD")
	if !ok {
		return nil
	}
	for i := range OwnershipFDs {
		fd := &OwnershipFDs[i]
		if fd.Op == op {
			return fd
		}
	}
	return nil
}

// Keep this list closed. In particular there is no indirect syscall
// entry that accepts an operation number or an address from user code.
var OwnershipFDs = [...]OwnershipFD{
	{"Read", "Read", 2, FDInt, FDWritable},
	{"Write", "Write", 2, FDInt, FDReadOnly},
	{"Pread", "Pread", 3, FDInt, FDWritable},
	{"Pwrite", "Pwrite", 3, FDInt, FDReadOnly},
	{"Openat", "Open", 4, FDInt, FDNoBorrow},
	{"Close", "Close", 1, FDStatus, FDNoBorrow},
	{"Fstat", "Fstat", 2, FDStatus, FDWritable},
	{"Dup", "Dup", 1, FDInt, FDNoBorrow},
	{"Dup2", "Dup2", 2, FDStatus, FDNoBorrow},
	{"Dup3", "Dup3", 3, FDStatus, FDNoBorrow},
	{"socket", "Socket", 3, FDInt, FDNoBorrow},
	{"Socketpair", "Socketpair", 3, FDPair, FDNoBorrow},
	{"bindInet4", "BindInet4", 2, FDStatus, FDReadOnly},
	{"connectInet4", "ConnectInet4", 2, FDStatus, FDReadOnly},
	{"bindInet6", "BindInet6", 2, FDStatus, FDReadOnly},
	{"connectInet6", "ConnectInet6", 2, FDStatus, FDReadOnly},
	{"Listen", "Listen", 2, FDStatus, FDNoBorrow},
	{"EpollCreate1", "EpollCreate1", 1, FDInt, FDNoBorrow},
	{"EpollCtl", "EpollCtl", 4, FDStatus, FDReadOnly},
	{"EpollWait", "EpollWait", 3, FDInt, FDWritable},
	{"Select", "Select", 5, FDInt, FDWritable},
	{"SetsockoptTimeval", "SetsockoptTimeval", 4, FDStatus, FDReadOnly},
	{"Shutdown", "Shutdown", 2, FDStatus, FDNoBorrow},
	{"GetsockoptInt", "GetsockoptInt", 3, FDInt, FDNoBorrow},
	{"SetsockoptInt", "SetsockoptInt", 4, FDStatus, FDNoBorrow},
}
