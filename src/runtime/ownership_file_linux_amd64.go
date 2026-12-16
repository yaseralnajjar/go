// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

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
)

var ownershipFileState uint8

// Yield before entering the kernel, while the buffer still belongs to
// the caller's frame. The scheduler resumes main only when every other
// goroutine has exited or needs a channel operation to make progress.
// No file descriptor or buffer pointer ever enters a scheduler queue.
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
	if ownershipFileState != ownershipFileScheduled {
		ownershipFatal()
	}
}

//go:nosplit
func ownershipReadFD(fd int, p []byte, table string) (int, string, string) {
	ownershipWaitFile()
	return ownershipFileResult(ownershipSysRead(fd, p), len(p), table)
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
	return ownershipFileResult(ownershipSysWrite(fd, p), len(p), table)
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
