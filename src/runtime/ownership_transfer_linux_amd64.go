// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

//go:noescape
func ownershipSysPipe2(pair *[2]int32, flags int) int

func ownershipSysSeek(fd int, offset int64, whence int) int
func ownershipSysFtruncate(fd int, length int64) int
func ownershipSysFallocate(fd int, mode uint32, off, length int64) int
func ownershipSysFsync(fd int) int
func ownershipSysFdatasync(fd int) int
func ownershipSysSyncFileRange(fd int, off, length int64, flags int) int

//go:noescape
func ownershipSysSendfile(outfd, infd int, offset *int64, count int) int

//go:noescape
func ownershipSysSplice(rfd int, roff *int64, wfd int, woff *int64, length, flags int) int

func ownershipSysTee(rfd, wfd, length, flags int) int

// The kernel returns two 32-bit descriptors. Do not lend the caller's
// Go int array to a kernel operation with a different element layout.
//
//go:nosplit
func ownershipPipe2FD(flags int, table string) ([2]int, string, string) {
	var pair [2]int32
	ownershipImmediateFile()
	n := ownershipSysPipe2(&pair, flags)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	if n != 0 {
		return [2]int{}, text, tag
	}
	return [2]int{int(pair[0]), int(pair[1])}, text, tag
}

// Only the range [-4095,-1] denotes an error. Some devices permit
// unsigned offsets which appear negative in the Go int64 result.
//
//go:nosplit
func ownershipSeekFD(fd int, offset int64, whence int, table string) (int64, string, string) {
	ownershipWaitFile()
	n := ownershipSysSeek(fd, offset, whence)
	ownershipEndFile()
	if n < -4095 {
		return int64(n), "", ""
	}
	off, text, tag := ownershipFileResult(n, 1<<63-1, table)
	return int64(off), text, tag
}

//go:nosplit
func ownershipFtruncateFD(fd int, length int64, table string) (string, string) {
	ownershipWaitFile()
	n := ownershipSysFtruncate(fd, length)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

//go:nosplit
func ownershipFallocateFD(fd int, mode uint32, off, length int64, table string) (string, string) {
	ownershipWaitFile()
	n := ownershipSysFallocate(fd, mode, off, length)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

//go:nosplit
func ownershipFsyncFD(fd int, table string) (string, string) {
	ownershipWaitFile()
	n := ownershipSysFsync(fd)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

//go:nosplit
func ownershipFdatasyncFD(fd int, table string) (string, string) {
	ownershipWaitFile()
	n := ownershipSysFdatasync(fd)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

//go:nosplit
func ownershipSyncFileRangeFD(fd int, off, length int64, flags int, table string) (string, string) {
	ownershipWaitFile()
	n := ownershipSysSyncFileRange(fd, off, length, flags)
	ownershipEndFile()
	_, text, tag := ownershipFileResult(n, 0, table)
	return text, tag
}

// A suspended frame retains exclusive access to each non-nil offset.
// The kernel may update it on a short transfer. Pass the original
// address and return the actual result, without retrying the operation.
//
//go:nosplit
func ownershipSendfileFD(outfd, infd int, offset *int64, count int, table string) (int, string, string) {
	ownershipWaitFile()
	ownershipIgnorePipe()
	n := ownershipSysSendfile(outfd, infd, offset, count)
	ownershipEndFile()
	return ownershipFileResult(n, count, table)
}

//go:nosplit
func ownershipSpliceFD(rfd int, roff *int64, wfd int, woff *int64, length, flags int, table string) (int64, string, string) {
	ownershipWaitFile()
	ownershipIgnorePipe()
	n := ownershipSysSplice(rfd, roff, wfd, woff, length, flags)
	ownershipEndFile()
	count, text, tag := ownershipFileResult(n, length, table)
	return int64(count), text, tag
}

//go:nosplit
func ownershipTeeFD(rfd, wfd, length, flags int, table string) (int64, string, string) {
	ownershipWaitFile()
	ownershipIgnorePipe()
	n := ownershipSysTee(rfd, wfd, length, flags)
	ownershipEndFile()
	count, text, tag := ownershipFileResult(n, length, table)
	return int64(count), text, tag
}
