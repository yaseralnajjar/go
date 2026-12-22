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

// SocketDisableIPv6 disables creation of IPv6 sockets for testing.
var SocketDisableIPv6 bool

// Socket creates a socket in the requested protocol family.
func Socket(domain, typ, proto int) (int, error) {
	if domain == AF_INET6 && SocketDisableIPv6 {
		return -1, EAFNOSUPPORT
	}
	return socket(domain, typ, proto)
}

// Dup duplicates a file descriptor.
//
//go:noescape
func Dup(oldfd int) (int, error)

// Dup2 replaces newfd with a duplicate of oldfd.
//
//go:noescape
func Dup2(oldfd, newfd int) error

// Dup3 duplicates oldfd with the supplied descriptor flags.
//
//go:noescape
func Dup3(oldfd, newfd, flags int) error

//go:noescape
func socket(domain, typ, proto int) (int, error)

// Socketpair creates a connected pair of sockets.
//
//go:noescape
func Socketpair(domain, typ, proto int) ([2]int, error)

// Select reports ready descriptors and updates the supplied sets and timeout.
//
//go:noescape
func Select(nfd int, r, w, e *FdSet, timeout *Timeval) (int, error)

// SetsockoptTimeval configures a socket send or receive timeout.
//
//go:noescape
func SetsockoptTimeval(fd, level, opt int, tv *Timeval) error

// Listen marks a socket as accepting incoming connections.
//
//go:noescape
func Listen(fd, backlog int) error

// Shutdown shuts down one or both directions of a connection.
//
//go:noescape
func Shutdown(fd, how int) error

// GetsockoptInt reads an integer socket option.
//
//go:noescape
func GetsockoptInt(fd, level, opt int) (int, error)

// SetsockoptInt sets an integer socket option.
//
//go:noescape
func SetsockoptInt(fd, level, opt, value int) error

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
