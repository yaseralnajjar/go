// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/abi/ownershipabi"
	"unsafe"
)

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

// Linux select consumes its inputs, including a whole final word even
// if nfd ends in the middle of it. Keep a private copy across probes.
// A G cannot simultaneously park in a channel select and a file wait.
// Reuse the scalar case words, never the offers or their ownership bits.
const ownershipSetWords = ownershipFDSetSize / 64

type ownershipMasks [3 * ownershipSetWords]uint64

var ownershipMainMasks ownershipMasks

//go:nosplit
//go:noinline
func ownershipPollMasks(gp *g) *ownershipMasks {
	if gp == &ownershipMainG {
		return &ownershipMainMasks
	}
	if ownershipWorkerFeatures&ownershipabi.WorkerMasks == 0 {
		ownershipFatal()
	}
	if ownershipWorkerFeatures&ownershipabi.WorkerSelect == 0 {
		return (*ownershipMasks)(ownershipScratchAt(gp.goid - 1))
	}
	s := ownershipSelectionAt(gp.goid - 1)
	if s.queued || s.send|s.recv|s.offered|s.messages != 0 {
		ownershipFatal()
	}
	return (*ownershipMasks)(s.values[:])
}

// Copy only the words Linux may touch. Preserve unused high bits for
// direct retries and leave ignored words in the caller's sets alone.
//
//go:nosplit
//go:noinline
func ownershipCopySets(m *ownershipMasks, nfd int, r, w, e unsafe.Pointer, save bool) {
	for i, p := range [3]unsafe.Pointer{r, w, e} {
		for j := 0; j < (nfd+63)/64; j++ {
			k := j & (ownershipSetWords - 1)
			index := i*ownershipSetWords + k
			set := (*[ownershipSetWords]uint64)(p)
			if save {
				var word uint64
				if set != nil {
					word = set[k]
				}
				m[index] = word
			} else if set != nil {
				set[k] = m[index]
			}
		}
	}
}

// The caller exclusively lends the sets and timeout through the wait.
// Only select may write the result. ppoll supplies a wakeup hint, which
// another reader can consume before this G runs again.
//
//go:nosplit
func ownershipSelectFD(nfd int, r, w, e, timeout unsafe.Pointer, table string) (int, string, string) {
	if uint(nfd) > ownershipFDSetSize {
		ownershipFatal()
	}
	tv := (*timeval)(timeout)
	immediate := tv != nil && tv.tv_sec == 0 && tv.tv_usec == 0
	var slot *ownershipInterest
	var masks *ownershipMasks
	var deadline uint64
	// Leave invalid, unnormalized and unrepresentable timeouts to Linux.
	const maxSeconds = (1<<63 - 1) / 1_000_000_000
	valid := tv == nil || uint64(tv.tv_sec) < maxSeconds && uint64(tv.tv_usec) < 1e6
	if !ownershipSerial && !immediate && valid {
		slot = ownershipPollSlot(getg())
		masks = ownershipPollMasks(getg())
		ownershipCopySets(masks, nfd, r, w, e, true)
		if tv != nil {
			deadline = ownershipNow() + uint64(tv.tv_sec)*1e9 + uint64(tv.tv_usec)*1e3
		}
	}
	for {
		ownershipWaitPoll(immediate || slot != nil)
		var zero timeval
		arg := timeout
		if slot != nil {
			arg = unsafe.Pointer(&zero)
		}
		if slot == nil && deadline != 0 {
			now := ownershipNow()
			us := uint64(0)
			if now < deadline {
				us = (deadline - now + 999) / 1000
			}
			tv.tv_sec, tv.tv_usec = int64(us/1e6), int64(us%1e6)
		}
		n := ownershipSysSelect(nfd, r, w, e, arg)
		if slot != nil {
			if n == 0 {
				ownershipCopySets(masks, nfd, r, w, e, false)
				*slot = ownershipInterest{fd: ownershipSelectBase + uint32(nfd), deadline: deadline}
			} else if tv != nil {
				now := ownershipNow()
				us := uint64(0)
				if now < deadline {
					us = (deadline - now) / 1000
				}
				tv.tv_sec, tv.tv_usec = int64(us/1e6), int64(us%1e6)
			}
		}
		ownershipEndFile()
		if slot == nil || n != 0 {
			return ownershipFileResult(n, 3*nfd, table)
		}
		if slot.entry < 0 || slot.fd != 0 {
			// Final zero probe at expiration, or a direct kernel wait with
			// the unspent timeout when the scheduler hands back this call.
			immediate = slot.entry < 0
			*slot = ownershipInterest{}
			slot = nil
		}
	}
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

func ownershipSysFcntl(fd, cmd, arg int) int

//go:nosplit
func ownershipFcntlFD(fd, cmd, arg int, table string) (int, string, string) {
	ownershipWaitFile()
	n := ownershipSysFcntl(fd, cmd, arg)
	ownershipEndFile()
	return ownershipFileResult(n, 1<<31-1, table)
}

//go:noescape
func ownershipSysRecvfrom(fd int, p []byte, flags int, addr *[112]byte, size *uint32) int

//go:nosplit
func ownershipRecvfromFD(fd int, p []byte, flags int, table string) (int, uint32, [112]byte, string, string) {
	var addr [112]byte
	var size uint32
	ownershipWaitFile()
	n := ownershipSysRecvfrom(fd, p, flags, &addr, &size)
	ownershipEndFile()
	// MSG_TRUNC can report the original datagram length even when
	// the kernel copied a shorter prefix. Never bound n by len(p).
	count, text, tag := ownershipFileResult(n, -1, table)
	// Preserve AF_UNSPEC versus an unsupported family before clearing
	// an address that cannot be represented by syscall.Sockaddr.
	family := uint32(addr[0]) | uint32(addr[1])<<8
	ownershipSocketAddress(n, &addr)
	return count, family, addr, text, tag
}
