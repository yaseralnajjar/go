// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

// Descriptor operations follow the same suspension protocol as Read
// and Write. These scalar operations use private fixed-size
// buffers on this goroutine's stack.
func ownershipSysDup(oldfd int) int
func ownershipSysDup2(oldfd, newfd int) int
func ownershipSysDup3(oldfd, newfd, flags int) int
func ownershipSysSocket(domain, typ, proto int) int
func ownershipSysListen(fd, backlog int) int
func ownershipSysShutdown(fd, how int) int

//go:noescape
func ownershipSysSocketpair(domain, typ, proto int, pair *[2]int32) int

//go:noescape
func ownershipSysGetsockoptInt(fd, level, opt int, value *int32, size *uint32) int

//go:noescape
func ownershipSysSetsockoptInt(fd, level, opt int, value *int32) int

const ownershipMaxFD = 1<<31 - 1 // Linux file descriptors are signed ints.

//go:nosplit
func ownershipDupFD(oldfd int, table string) (int, string, string) {
	ownershipWaitFile()
	n := ownershipSysDup(oldfd)
	ownershipEndFile()
	return ownershipFileResult(n, ownershipMaxFD, table)
}

// The kernel returns the new descriptor on success. The Go functions
// expose only the error, including when oldfd and newfd coincide.
//
//go:nosplit
func ownershipDup2FD(oldfd, newfd int, table string) (string, string) {
	ownershipWaitFile()
	n := ownershipSysDup2(oldfd, newfd)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, ownershipMaxFD, table)
	return text, tag
}

//go:nosplit
func ownershipDup3FD(oldfd, newfd, flags int, table string) (string, string) {
	ownershipWaitFile()
	n := ownershipSysDup3(oldfd, newfd, flags)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, ownershipMaxFD, table)
	return text, tag
}

//go:nosplit
func ownershipSocketFD(domain, typ, proto int, table string) (int, string, string) {
	ownershipImmediateFile()
	n := ownershipSysSocket(domain, typ, proto)
	ownershipEndFile()
	return ownershipFileResult(n, ownershipMaxFD, table)
}

// Only publish a pair on success. The syscall writes two 32-bit
// descriptors even on a target with a 64-bit Go int.
//
//go:nosplit
func ownershipSocketpairFD(domain, typ, proto int, table string) ([2]int, string, string) {
	var pair [2]int32
	ownershipImmediateFile()
	n := ownershipSysSocketpair(domain, typ, proto, &pair)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	if n != 0 {
		return [2]int{}, text, tag
	}
	return [2]int{int(pair[0]), int(pair[1])}, text, tag
}

//go:nosplit
func ownershipListenFD(fd, backlog int, table string) (string, string) {
	ownershipWaitFile()
	n := ownershipSysListen(fd, backlog)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

//go:nosplit
func ownershipShutdownFD(fd, how int, table string) (string, string) {
	ownershipWaitFile()
	n := ownershipSysShutdown(fd, how)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

// Like syscall.GetsockoptInt, supply a zeroed int32 and the exact
// length of its storage. Some options initialize fewer than four bytes.
//
//go:nosplit
func ownershipGetsockoptIntFD(fd, level, opt int, table string) (int, string, string) {
	var value int32
	size := uint32(4)
	ownershipWaitFile()
	n := ownershipSysGetsockoptInt(fd, level, opt, &value, &size)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return int(value), text, tag
}

//go:nosplit
func ownershipSetsockoptIntFD(fd, level, opt, value int, table string) (string, string) {
	v := int32(value)
	ownershipWaitFile()
	n := ownershipSysSetsockoptInt(fd, level, opt, &v)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

const ownershipFDSetSize = 1024

//go:noescape
func ownershipSysSelect(nfd int, r, w, e, timeout unsafe.Pointer) int

//go:noescape
func ownershipSysSetsockoptTimeval(fd, level, opt int, tv unsafe.Pointer) int

// The caller exclusively lends the sets and timeout through the wait.
// Linux rounds nfd up to a whole word. Each mask holds 16 words and
// each descriptor can contribute once per supplied mask to the result.
//
//go:nosplit
func ownershipSelectFD(nfd int, r, w, e, timeout unsafe.Pointer, table string) (int, string, string) {
	if uint(nfd) > ownershipFDSetSize {
		ownershipFatal()
	}
	tv := (*timeval)(timeout)
	ownershipWaitPoll(tv != nil && tv.tv_sec == 0 && tv.tv_usec == 0)
	n := ownershipSysSelect(nfd, r, w, e, timeout)
	ownershipEndFile()
	return ownershipFileResult(n, 3*nfd, table)
}

// Only the two Linux socket timeout options take the checked timeval
// layout here. Recheck these limits at the kernel boundary.
//
//go:nosplit
func ownershipSetsockoptTimevalFD(fd, level, opt int, tv unsafe.Pointer, table string) (string, string) {
	if level != 1 || opt != 20 && opt != 21 {
		ownershipFatal()
	}
	ownershipWaitFile()
	n := ownershipSysSetsockoptTimeval(fd, level, opt, tv)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

//go:noescape
func ownershipSysBindInet4(fd int, addr unsafe.Pointer) int

//go:nosplit
func ownershipBindInet4FD(fd int, addr unsafe.Pointer, table string) (string, string) {
	ownershipWaitFile()
	n := ownershipSysBindInet4(fd, addr)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

//go:noescape
func ownershipSysConnectInet4(fd int, addr unsafe.Pointer) int

//go:nosplit
func ownershipConnectInet4FD(fd int, addr unsafe.Pointer, table string) (string, string) {
	ownershipWaitFile()
	n := ownershipSysConnectInet4(fd, addr)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

//go:noescape
func ownershipSysBindInet6(fd int, addr unsafe.Pointer) int

//go:nosplit
func ownershipBindInet6FD(fd int, addr unsafe.Pointer, table string) (string, string) {
	ownershipWaitFile()
	n := ownershipSysBindInet6(fd, addr)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

//go:noescape
func ownershipSysConnectInet6(fd int, addr unsafe.Pointer) int

//go:nosplit
func ownershipConnectInet6FD(fd int, addr unsafe.Pointer, table string) (string, string) {
	ownershipWaitFile()
	n := ownershipSysConnectInet6(fd, addr)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

// The kernel borrows a private RawSockaddrAny and a socklen_t until
// the synchronous call finishes. Each assembly leaf initializes the
// length immediately before entering the kernel. The linker verifies
// that bound. Neither address escapes to the calling package.
//
//go:noescape
func ownershipSysAccept4(fd int, addr *[112]byte, size *uint32, flags int) int

//go:noescape
func ownershipSysGetsockname(fd int, addr *[112]byte, size *uint32) int

//go:noescape
func ownershipSysGetpeername(fd int, addr *[112]byte, size *uint32) int

// Mirror syscall.anyToSockaddr on Linux. Only these families yield
// non-nil interfaces. Keep the full payload for checked projections,
// even when the caller only tests for nil.
//
//go:nosplit
//go:noinline
func ownershipSocketAddress(n int, addr *[112]byte) {
	if n >= 0 && addr[1] == 0 {
		switch addr[0] {
		case 1, 2, 10, 16, 17: // UNIX, INET, INET6, NETLINK, PACKET
			return
		}
	}
	*addr = [112]byte{}
}

//go:nosplit
func ownershipAccept4FD(fd, flags int, table string) (int, uint32, [112]byte, string, string) {
	var addr [112]byte
	var size uint32
	ownershipWaitFile()
	n := ownershipSysAccept4(fd, &addr, &size, flags)
	ownershipEndFile()
	fd, text, tag := ownershipFileResult(n, ownershipMaxFD, table)
	ownershipSocketAddress(n, &addr)
	return fd, size, addr, text, tag
}

//go:nosplit
func ownershipGetsocknameFD(fd int, table string) ([112]byte, string, string) {
	var addr [112]byte
	var size uint32
	ownershipImmediateFile()
	n := ownershipSysGetsockname(fd, &addr, &size)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	ownershipSocketAddress(n, &addr)
	return addr, text, tag
}

//go:nosplit
func ownershipGetpeernameFD(fd int, table string) ([112]byte, string, string) {
	var addr [112]byte
	var size uint32
	ownershipImmediateFile()
	n := ownershipSysGetpeername(fd, &addr, &size)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	ownershipSocketAddress(n, &addr)
	return addr, text, tag
}
