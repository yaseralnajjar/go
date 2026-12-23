// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/runtime/syscall/linux"
	"unsafe"
)

// Keep the netpoll record and the checked syscall layout in sync.
var _ [12]byte = [unsafe.Sizeof(linux.EpollEvent{})]byte{}

func ownershipSysEpollCreate1(flag int) int

//go:noescape
func ownershipSysEpollCtl(epfd, op, fd int, event *linux.EpollEvent) int

//go:noescape
func ownershipSysEpollWait(epfd int, events []linux.EpollEvent, msec int) int

//go:nosplit
func ownershipEpollCreate1FD(flag int, table string) (int, string, string) {
	ownershipImmediateFile()
	n := ownershipSysEpollCreate1(flag)
	ownershipEndFile()
	return ownershipFileResult(n, ownershipMaxFD, table)
}

//go:nosplit
func ownershipEpollCtlFD(epfd, op, fd int, event *linux.EpollEvent, table string) (string, string) {
	ownershipImmediateFile()
	n := ownershipSysEpollCtl(epfd, op, fd, event)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

// One descriptor helper can wait for a whole interest list. The worker
// retains exclusive access to the output vector across suspension.
//
//go:nosplit
func ownershipEpollWaitFD(epfd int, events []linux.EpollEvent, msec int, table string) (int, string, string) {
	ownershipWaitPoll(msec == 0)
	n := ownershipSysEpollWait(epfd, events, msec)
	ownershipEndFile()
	return ownershipFileResult(n, len(events), table)
}
