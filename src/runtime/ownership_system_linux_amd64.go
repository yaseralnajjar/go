// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

func ownershipSysGetpid() int
func ownershipSysGetppid() int
func ownershipSysGettid() int
func ownershipSysGetuid() int
func ownershipSysGeteuid() int
func ownershipSysGetgid() int
func ownershipSysGetegid() int

func ownershipSysGetpgid(pid int) int
func ownershipSysGetpriority(which, who int) int

//go:noescape
func ownershipSysGetrlimit(resource int, rlim unsafe.Pointer) int

//go:noescape
func ownershipSysSetrlimit(resource int, rlim unsafe.Pointer) int

//go:noescape
func ownershipSysGetrusage(who int, rusage unsafe.Pointer) int

//go:noescape
func ownershipSysSysinfo(info unsafe.Pointer) int

//go:noescape
func ownershipSysUname(buf unsafe.Pointer) int

//go:nosplit
func ownershipGetpgidFD(pid int, table string) (int, string, string) {
	ownershipImmediateFile()
	n := ownershipSysGetpgid(pid)
	ownershipEndFile()
	return ownershipFileResult(n, 1<<31-1, table)
}

//go:nosplit
func ownershipGetpriorityFD(which, who int, table string) (int, string, string) {
	ownershipWaitFile()
	n := ownershipSysGetpriority(which, who)
	ownershipEndFile()
	return ownershipFileResult(n, 1<<31-1, table)
}

//go:nosplit
func ownershipGetrlimitFD(resource int, rlim unsafe.Pointer, table string) (string, string) {
	ownershipImmediateFile()
	n := ownershipSysGetrlimit(resource, rlim)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

//go:nosplit
func ownershipSetrlimitFD(resource int, rlim unsafe.Pointer, table string) (string, string) {
	ownershipImmediateFile()
	n := ownershipSysSetrlimit(resource, rlim)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

//go:nosplit
func ownershipGetrusageFD(who int, rusage unsafe.Pointer, table string) (string, string) {
	ownershipImmediateFile()
	n := ownershipSysGetrusage(who, rusage)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

//go:nosplit
func ownershipSysinfoFD(info unsafe.Pointer, table string) (string, string) {
	ownershipImmediateFile()
	n := ownershipSysSysinfo(info)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

//go:nosplit
func ownershipUnameFD(buf unsafe.Pointer, table string) (string, string) {
	ownershipImmediateFile()
	n := ownershipSysUname(buf)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}
