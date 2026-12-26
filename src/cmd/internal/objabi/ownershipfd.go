// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package objabi

import "strings"

// OwnershipFD identifies a synchronous kernel operation. Except for raw
// integer queries, its public Go result ends in error. The compiler checks
// argument types and the linker checks the path to the kernel.
type OwnershipFD struct {
	Name   string // declaration in Package()
	Op     string // runtime symbol stem
	Params fdParams
	Result OwnershipFDResult
}

type OwnershipFDResult uint8

const (
	FDStatus     OwnershipFDResult = iota // error only
	FDRawInt                              // no arguments, no errno conversion or scheduling boundary
	FDInt                                 // count, descriptor or option value
	FDPair                                // two descriptors, returned together
	FDInt64                               // file offset or transfer count
	FDAddress                             // socket address
	FDSocketInfo                          // count or descriptor, metadata word and socket address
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

// OwnershipFDParam binds a Go argument layout and its kernel access
// mode. The compiler and escape analysis use the same argument order.
// No parameter grants the kernel a reference beyond the synchronous call.
type OwnershipFDParam uint8
type fdParams []OwnershipFDParam

const (
	FDWord        OwnershipFDParam = iota // int
	FDFlags                               // uint32
	FDOffset                              // int64
	FDPath                                // string
	FDPosition                            // *int64
	FDSource                              // []byte
	FDDestination                         // []byte
	FDStat                                // *Stat_t
	FDRlimit                              // *Rlimit written by prlimit64
	FDRlimitIn                            // *Rlimit read by prlimit64
	FDRusage                              // *Rusage
	FDSysinfo                             // *Sysinfo_t
	FDUtsname                             // *Utsname
	FDEvent                               // *EpollEvent
	FDEvents                              // []EpollEvent
	FDSet                                 // *FdSet
	FDTimeout                             // *Timeval updated by select
	FDDuration                            // *Timeval read by setsockopt
	FDInet4                               // *RawSockaddrInet4
	FDInet6                               // *RawSockaddrInet6
)

func (p OwnershipFDParam) Borrow() OwnershipFDBorrow {
	switch p {
	case FDSource, FDRlimitIn, FDEvent, FDDuration, FDInet4, FDInet6:
		return FDReadOnly
	case FDPosition, FDDestination, FDStat, FDRlimit, FDRusage, FDSysinfo, FDUtsname, FDEvents, FDSet, FDTimeout:
		return FDWritable
	}
	return FDNoBorrow
}

// Package binds the entry to its declaring package. Only the poller
// requests a per-call nonblocking transfer on a managed stream.
func (fd *OwnershipFD) Package() string {
	switch fd.Op {
	case "Recv", "Send":
		return "internal/poll"
	}
	return "syscall"
}

// Runtime returns the exact ABIInternal entry the compiler can call.
// A parameterless query needs no Go shim or references into a user frame.
func (fd *OwnershipFD) Runtime() string {
	if fd.Result == FDRawInt {
		return "ownershipSys" + fd.Op
	}
	return "ownership" + fd.Op + "FD"
}

// OwnershipFDEntry accepts an unqualified runtime symbol name.
// Callers must verify the package identity before using its effects.
func OwnershipFDEntry(name string) *OwnershipFD {
	op, ok := strings.CutPrefix(name, "ownership")
	if !ok {
		return nil
	}
	if wrapped, ok := strings.CutSuffix(op, "FD"); ok {
		op = wrapped
	} else if direct, ok := strings.CutPrefix(op, "Sys"); ok {
		op = direct
	} else {
		return nil
	}
	for i := range OwnershipFDs {
		fd := &OwnershipFDs[i]
		if fd.Op == op && fd.Runtime() == name {
			return fd
		}
	}
	return nil
}

// Keep this list closed. In particular there is no indirect syscall
// entry that accepts an operation number or an address from user code.
var OwnershipFDs = [...]OwnershipFD{
	{"Getpid", "Getpid", nil, FDRawInt},
	{"Getppid", "Getppid", nil, FDRawInt},
	{"Gettid", "Gettid", nil, FDRawInt},
	{"Getuid", "Getuid", nil, FDRawInt},
	{"Geteuid", "Geteuid", nil, FDRawInt},
	{"Getgid", "Getgid", nil, FDRawInt},
	{"Getegid", "Getegid", nil, FDRawInt},
	{"Getpgid", "Getpgid", fdParams{FDWord}, FDInt},
	{"Getpriority", "Getpriority", fdParams{FDWord, FDWord}, FDInt},
	{"Getrlimit", "Getrlimit", fdParams{FDWord, FDRlimit}, FDStatus},
	{"setrlimit", "Setrlimit", fdParams{FDWord, FDRlimitIn}, FDStatus},
	{"Getrusage", "Getrusage", fdParams{FDWord, FDRusage}, FDStatus},
	{"Sysinfo", "Sysinfo", fdParams{FDSysinfo}, FDStatus},
	{"Uname", "Uname", fdParams{FDUtsname}, FDStatus},
	{"RecvStream", "Recv", fdParams{FDWord, FDDestination}, FDInt},
	{"SendStream", "Send", fdParams{FDWord, FDSource}, FDInt},
	{"Read", "Read", fdParams{FDWord, FDDestination}, FDInt},
	{"Write", "Write", fdParams{FDWord, FDSource}, FDInt},
	{"Pread", "Pread", fdParams{FDWord, FDDestination, FDOffset}, FDInt},
	{"Pwrite", "Pwrite", fdParams{FDWord, FDSource, FDOffset}, FDInt},
	{"Openat", "Open", fdParams{FDWord, FDPath, FDWord, FDFlags}, FDInt},
	{"Close", "Close", fdParams{FDWord}, FDStatus},
	{"Fstat", "Fstat", fdParams{FDWord, FDStat}, FDStatus},
	{"Dup", "Dup", fdParams{FDWord}, FDInt},
	{"Dup2", "Dup2", fdParams{FDWord, FDWord}, FDStatus},
	{"Dup3", "Dup3", fdParams{FDWord, FDWord, FDWord}, FDStatus},
	{"pipePair", "Pipe2", fdParams{FDWord}, FDPair},
	{"Seek", "Seek", fdParams{FDWord, FDOffset, FDWord}, FDInt64},
	{"Ftruncate", "Ftruncate", fdParams{FDWord, FDOffset}, FDStatus},
	{"Fallocate", "Fallocate", fdParams{FDWord, FDFlags, FDOffset, FDOffset}, FDStatus},
	{"Fsync", "Fsync", fdParams{FDWord}, FDStatus},
	{"Fdatasync", "Fdatasync", fdParams{FDWord}, FDStatus},
	{"SyncFileRange", "SyncFileRange", fdParams{FDWord, FDOffset, FDOffset, FDWord}, FDStatus},
	{"Sendfile", "Sendfile", fdParams{FDWord, FDWord, FDPosition, FDWord}, FDInt},
	{"Splice", "Splice", fdParams{FDWord, FDPosition, FDWord, FDPosition, FDWord, FDWord}, FDInt64},
	{"Tee", "Tee", fdParams{FDWord, FDWord, FDWord, FDWord}, FDInt64},
	{"socket", "Socket", fdParams{FDWord, FDWord, FDWord}, FDInt},
	{"Socketpair", "Socketpair", fdParams{FDWord, FDWord, FDWord}, FDPair},
	{"bindInet4", "BindInet4", fdParams{FDWord, FDInet4}, FDStatus},
	{"connectInet4", "ConnectInet4", fdParams{FDWord, FDInet4}, FDStatus},
	{"bindInet6", "BindInet6", fdParams{FDWord, FDInet6}, FDStatus},
	{"connectInet6", "ConnectInet6", fdParams{FDWord, FDInet6}, FDStatus},
	{"fcntl", "Fcntl", fdParams{FDWord, FDWord, FDWord}, FDInt},
	{"recvfrom", "Recvfrom", fdParams{FDWord, FDDestination, FDWord}, FDSocketInfo},
	{"accept4", "Accept4", fdParams{FDWord, FDWord}, FDSocketInfo},
	{"getsockname", "Getsockname", fdParams{FDWord}, FDAddress},
	{"getpeername", "Getpeername", fdParams{FDWord}, FDAddress},
	{"Listen", "Listen", fdParams{FDWord, FDWord}, FDStatus},
	{"EpollCreate1", "EpollCreate1", fdParams{FDWord}, FDInt},
	{"EpollCtl", "EpollCtl", fdParams{FDWord, FDWord, FDWord, FDEvent}, FDStatus},
	{"EpollWait", "EpollWait", fdParams{FDWord, FDEvents, FDWord}, FDInt},
	{"Select", "Select", fdParams{FDWord, FDSet, FDSet, FDSet, FDTimeout}, FDInt},
	{"SetsockoptTimeval", "SetsockoptTimeval", fdParams{FDWord, FDWord, FDWord, FDDuration}, FDStatus},
	{"Shutdown", "Shutdown", fdParams{FDWord, FDWord}, FDStatus},
	{"GetsockoptInt", "GetsockoptInt", fdParams{FDWord, FDWord, FDWord}, FDInt},
	{"SetsockoptInt", "SetsockoptInt", fdParams{FDWord, FDWord, FDWord, FDWord}, FDStatus},
}
