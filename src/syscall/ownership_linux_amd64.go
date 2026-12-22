// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package syscall provides synchronous file descriptor I/O.
package syscall

import "internal/strconv/decimal"

var (
	Stdin  = 0
	Stdout = 1
	Stderr = 2
)

// Errno is a Linux error number.
type Errno uintptr

func (e Errno) Error() string {
	if e > 0 && e <= 4095 {
		text := errnoText(int(e))
		return text
	}
	digits := decimal.Format(uint64(e), int(e) < 0)
	return "errno " + digits
}

//go:noescape
func errnoText(n int) string

// Signal is a Linux signal number.
type Signal int

// Open opens path relative to the current working directory.
func Open(path string, mode int, perm uint32) (int, error) {
	return Openat(_AT_FDCWD, path, mode|O_LARGEFILE, perm)
}

// Openat opens path relative to dirfd.
//
//go:noescape
func Openat(dirfd int, path string, flags int, mode uint32) (int, error)

// Fstat reports file status for the open descriptor fd.
//
//go:noescape
func Fstat(fd int, stat *Stat_t) error

// Close closes fd.
//
//go:noescape
func Close(fd int) error

// Pread reads from fd at offset without changing the file offset.
//
//go:noescape
func Pread(fd int, p []byte, offset int64) (int, error)

// Pwrite writes to fd at offset without changing the file offset.
//
//go:noescape
func Pwrite(fd int, p []byte, offset int64) (int, error)

// Read reads up to len(p) bytes from fd. The kernel has finished using p
// when the call returns, including on interruption.
//
//go:noescape
func Read(fd int, p []byte) (int, error)

// Write writes up to len(p) bytes to fd.
//
//go:noescape
func Write(fd int, p []byte) (int, error)

func (e Errno) Temporary() bool {
	return e == EINTR || e == EMFILE || e == ENFILE || e.Timeout()
}

func (e Errno) Timeout() bool {
	return e == EAGAIN || e == EWOULDBLOCK || e == ETIMEDOUT
}
