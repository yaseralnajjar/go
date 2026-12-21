// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/runtime/atomic"
	"unsafe"
)

// These leaves execute exactly one system call. In particular, leave
// short operations and EINTR visible to syscall.Read and syscall.Write.
//
//go:noescape
func ownershipSysRead(fd int, p []byte) int

//go:noescape
func ownershipSysWrite(fd int, p []byte) int

// The scheduler is the only writer outside ownershipWaitFile. A
// worker may never enter either file operation (verified at link time).
// Without a worker scheduler this word stays zero.
const (
	ownershipFileDirect = iota
	ownershipFileScheduled
	ownershipFileWaiting
	ownershipFileActive // a helper owns main until the system call returns
)

var ownershipFileState uint8

// Yield before entering the kernel, while the buffer still belongs to
// the caller's frame. If other goroutines can make progress, the
// scheduler can dispatch this frame on a helper until ownershipEndFile.
// No descriptor or buffer pointer ever enters a scheduler queue.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipWaitFile() {
	if ownershipFileState == ownershipFileDirect {
		return
	}
	if ownershipFileState != ownershipFileScheduled {
		ownershipFatal()
	}
	ownershipFileState = ownershipFileWaiting
	ownershipPark(_Grunnable)
	if ownershipFileState != ownershipFileScheduled && ownershipFileState != ownershipFileActive {
		ownershipFatal()
	}
}

// Only the syscall and its immediate setup can run on another M.
// Resume on the scheduler M before processing results or errors.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipEndFile() {
	if ownershipFileState != ownershipFileActive {
		return
	}
	ownershipPark(_Grunnable)
	if ownershipFileState != ownershipFileScheduled {
		ownershipFatal()
	}
}

//go:nosplit
func ownershipReadFD(fd int, p []byte, table string) (int, string, string) {
	ownershipWaitFile()
	n := ownershipSysRead(fd, p)
	ownershipEndFile()
	return ownershipFileResult(n, len(p), table)
}

// A raw syscall.Write to a closed pipe returns EPIPE, including on
// descriptors 1 and 2. The hosted runtime catches SIGPIPE and leaves
// any decision to re-raise it to os.File. The checked executable has
// no signal handlers. Ignore SIGPIPE before the first write instead.
// Only main can enter this path, including in a worker program.
var ownershipPipeReady bool

//go:nosplit
func ownershipWriteFD(fd int, p []byte, table string) (int, string, string) {
	ownershipWaitFile()
	if !ownershipPipeReady {
		sa := sigactiont{sa_handler: _SIG_IGN}
		if rt_sigaction(_SIGPIPE, &sa, nil, unsafe.Sizeof(sa.sa_mask)) != 0 {
			ownershipFatal()
		}
		ownershipPipeReady = true
	}
	n := ownershipSysWrite(fd, p)
	ownershipEndFile()
	return ownershipFileResult(n, len(p), table)
}

//go:nosplit
func ownershipErrnoText(n int, table string) string {
	if n < 1 || n > 4095 {
		return ""
	}
	_, s, _ := ownershipFileResult(-n, 0, table)
	return s
}

// The compiler packs adjacent uint16 offsets followed by the error
// records. Both strings point into immutable executable storage.
// Validate both offsets before constructing either string.
//
//go:nosplit
//go:noinline
func ownershipFileResult(n, limit int, table string) (int, string, string) {
	if n >= 0 {
		if n > limit {
			ownershipFatal()
		}
		return n, "", ""
	}
	const header = 4096 * 2
	if n < -4095 || len(table) < header {
		ownershipFatal()
	}
	base := unsafe.Pointer(unsafe.StringData(table))
	start := int(*(*uint16)(unsafe.Add(base, 2*(-n-1))))
	end := int(*(*uint16)(unsafe.Add(base, 2*(-n))))
	if start < header || start+2 >= end || end > len(table) {
		ownershipFatal()
	}
	data := unsafe.Add(base, start)
	if int(*(*uint16)(data)) != -n {
		ownershipFatal()
	}
	text := stringStruct{unsafe.Add(data, 2), end - start - 2}
	tag := stringStruct{data, 2}
	return -1, *(*string)(unsafe.Pointer(&text)), *(*string)(unsafe.Pointer(&tag))
}

// Use the first compute slot. If even one helper has started, a
// subsequent descriptor operation never needs another thread.
const ownershipFileThread = 0

// The first helper is unavailable to compute batches while it owns
// main. Check for completion between dispatches. When idle, sleep
// until the helper acknowledges or the next worker timer is due.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipFileReady(idle bool) bool {
	t := &ownershipAux[ownershipFileThread]
	if !t.file {
		ownershipFatal()
	}
	const job uint32 = 1
	for {
		word := atomic.Load(&t.job)
		if word&^ownershipWaiting == 0 {
			return true
		}
		if word&^ownershipWaiting != job {
			ownershipFatal()
		}
		if !idle {
			return false
		}
		var ts timespec
		var timeout *timespec
		if id := ownershipHandoff.timers.root; id != 0 {
			_, first := ownershipTimerSlot(id)
			now := ownershipNow()
			if first.word <= now {
				return false
			}
			d := first.word - now
			ts.tv_sec, ts.tv_nsec = int64(d/1e9), int64(d%1e9)
			timeout = &ts
		}
		if word == job && !atomic.Cas(&t.job, job, job|ownershipWaiting) {
			continue
		}
		const timedOut = 110 // Linux amd64 ETIMEDOUT
		r := futex(unsafe.Pointer(&t.job), _FUTEX_WAIT_PRIVATE, job|ownershipWaiting, timeout, nil, 0)
		if r != 0 && r != -_EINTR && r != -_EAGAIN && r != -timedOut {
			ownershipFatal()
		}
	}
}
