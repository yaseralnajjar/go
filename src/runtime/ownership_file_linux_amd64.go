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
func ownershipSysRecv(fd int, p []byte) int

//go:noescape
func ownershipSysSend(fd int, p []byte) int

//go:noescape
func ownershipSysRead(fd int, p []byte) int

//go:noescape
func ownershipSysWrite(fd int, p []byte) int

//go:noescape
func ownershipSysPread(fd int, p []byte, offset int64) int

//go:noescape
func ownershipSysPwrite(fd int, p []byte, offset int64) int

//go:noescape
func ownershipSysOpen(dirfd int, name *byte, flags int, mode uint32) int

//go:noescape
func ownershipSysFstat(fd int, stat unsafe.Pointer) int

func ownershipSysClose(fd int) int

// Only the scheduler and main access the main descriptor state.
const (
	ownershipFileScheduled = iota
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
	if !ownershipSerial {
		ownershipPark(_Gsyscall)
	}
}

// Like the upstream //sysnb wrappers, run nonblocking operations on
// the current M. Keep the scheduling boundary at completion. Only the
// running G touches its wait reason until the park detaches it.

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipImmediateFile() {
	if !ownershipSerial {
		getg().waitreason = waitReasonIOWait
	}
}

// A zero-timeout probe also cannot wait for another goroutine to
// make a descriptor ready.

//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipWaitPoll(immediate bool) {
	if immediate {
		ownershipImmediateFile()
	} else {
		ownershipWaitFile()
	}
}

// A helper may execute the system call without the P.
// Resume with the P before processing results or errors.
//
//go:nosplit
//go:noinline
//go:nowritebarrierrec
func ownershipEndFile() {
	if ownershipSerial {
		return
	}
	gp := getg()
	status := uint32(_Grunnable)
	if gp.waitreason == waitReasonIOWait {
		// A poll has no helper to signal the scheduler. Return the
		// detached G through the descriptor path, even in a batch.
		status = _Gsyscall
	} else if gp == &ownershipMainG && ownershipFileState != ownershipFileActive {
		return
	}
	ownershipPark(status)
	if gp.waitreason != waitReasonZero || gp == &ownershipMainG && ownershipFileState != ownershipFileScheduled {
		ownershipFatal()
	}
}

// The poller waits separately after EAGAIN. MSG_DONTWAIT applies to
// this call even if another descriptor shares the file status flags.
// Keep the completion park on all paths, including short transfers.
//
//go:nosplit
func ownershipRecvFD(fd int, p []byte, table string) (int, string, string) {
	ownershipImmediateFile()
	n := ownershipSysRecv(fd, p)
	ownershipEndFile()
	return ownershipFileResult(n, len(p), table)
}

//go:nosplit
func ownershipSendFD(fd int, p []byte, table string) (int, string, string) {
	ownershipImmediateFile()
	n := ownershipSysSend(fd, p)
	ownershipEndFile()
	return ownershipFileResult(n, len(p), table)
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
// Publish the disposition once. A late first writer must not overwrite
// a concurrent os.File.Write restoring the default action.
var ownershipPipeReady uint32

//go:nosplit
//go:noinline
func ownershipIgnorePipe() {
	if atomic.Load(&ownershipPipeReady) == 2 {
		return
	}
	if atomic.Cas(&ownershipPipeReady, 0, 1) {
		sa := sigactiont{sa_handler: _SIG_IGN}
		if rt_sigaction(_SIGPIPE, &sa, nil, unsafe.Sizeof(sa.sa_mask)) != 0 {
			ownershipFatal()
		}
		atomic.Store(&ownershipPipeReady, 2)
		return
	}
	// The installer is on an M and performs only rt_sigaction.
	for atomic.Load(&ownershipPipeReady) != 2 {
	}
}

//go:noescape
func ownershipSysRaisePipe(mask *uint64)

// Like sigpipe in the hosted runtime, restore the default action and
// deliver SIGPIPE on the writing thread. There are no registered Go
// signal handlers in checked programs.
//
//go:nosplit
//go:noinline
func ownershipSigpipe() {
	sa := sigactiont{sa_handler: _SIG_DFL}
	if rt_sigaction(_SIGPIPE, &sa, nil, unsafe.Sizeof(sa.sa_mask)) != 0 {
		ownershipFatal()
	}
	mask := uint64(1 << (_SIGPIPE - 1))
	ownershipSysRaisePipe(&mask)
	ownershipFatal()
}

//go:nosplit
func ownershipWriteFD(fd int, p []byte, table string) (int, string, string) {
	ownershipWaitFile()
	ownershipIgnorePipe()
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
		// Transfer counts use the Linux size_t convention even when the
		// calling Go code supplied a negative int. Validate the returned
		// count without changing the value passed to the kernel.
		if uint(n) > uint(limit) {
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

//go:nosplit
func ownershipPreadFD(fd int, p []byte, offset int64, table string) (int, string, string) {
	ownershipWaitFile()
	n := ownershipSysPread(fd, p, offset)
	ownershipEndFile()
	return ownershipFileResult(n, len(p), table)
}

//go:nosplit
func ownershipPwriteFD(fd int, p []byte, offset int64, table string) (int, string, string) {
	ownershipWaitFile()
	n := ownershipSysPwrite(fd, p, offset)
	ownershipEndFile()
	return ownershipFileResult(n, len(p), table)
}

// The kernel reads a NUL-terminated path. Copy the visible bytes into
// zeroed storage before handing the frame to a helper. Release the copy
// back on the scheduler, for both a descriptor and an error result.
//
//go:nosplit
func ownershipOpenFD(dirfd int, path string, flags int, mode uint32, table string) (int, string, string) {
	const (
		pathMax = 4096 // Linux PATH_MAX includes the trailing NUL.
		invalid = 22   // EINVAL
	)
	// BytePtrFromString rejects an embedded NUL before openat can
	// reject an overlong path. Scan even the part beyond PATH_MAX.
	hasNUL := false
	for i := 0; i < len(path); i++ {
		if path[i] == 0 {
			hasNUL = true
			break
		}
	}
	// Linux inspects at most PATH_MAX bytes. Keep the full prefix
	// even if it contains no terminator. The kernel checks flags
	// before copying the name and decides which error to report.
	size := uintptr(min(len(path), pathMax)) + 1
	var name unsafe.Pointer
	if !hasNUL {
		name = ownershipAlloc(size)
		memmove(name, unsafe.Pointer(unsafe.StringData(path)), size-1)
	}

	// Every descriptor call is a scheduling point, including a local
	// conversion error. Hold the P for allocation and release.
	n := -invalid
	ownershipWaitFile()
	if !hasNUL {
		n = ownershipSysOpen(dirfd, (*byte)(name), flags, mode)
	}
	ownershipEndFile()
	if !hasNUL {
		ownershipFree(name, size)
	}
	fd, text, tag := ownershipFileResult(n, 1<<31-1, table)
	if hasNUL {
		// The Go wrapper returns the zero descriptor on conversion
		// failure. A kernel error returns -1, including kernel EINVAL.
		fd = 0
	}
	return fd, text, tag
}

// The compiler checks the stat layout and lends the entire record
// exclusively until the caller returns from the scheduler.
//
//go:nosplit
func ownershipFstatFD(fd int, stat unsafe.Pointer, table string) (string, string) {
	ownershipWaitFile()
	n := ownershipSysFstat(fd, stat)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

// Never retry close after EINTR. The descriptor may already be reused.
//
//go:nosplit
func ownershipCloseFD(fd int, table string) (string, string) {
	ownershipWaitFile()
	n := ownershipSysClose(fd)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}
