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

//go:noescape
func fcntl(fd, cmd, arg int) (int, error)

// Exit terminates the calling process with the given status.
// Implemented by the runtime.
//
//go:noescape
func Exit(code int)

// CloseOnExec marks fd to be closed on exec.
func CloseOnExec(fd int) { fcntl(fd, F_SETFD, FD_CLOEXEC) }

// SetNonblock sets or clears O_NONBLOCK, preserving other status flags.
func SetNonblock(fd int, nonblocking bool) error {
	flag, err := fcntl(fd, F_GETFL, 0)
	if err != nil {
		return err
	}
	if (flag&O_NONBLOCK != 0) == nonblocking {
		return nil
	}
	if nonblocking {
		flag |= O_NONBLOCK
	} else {
		flag &^= O_NONBLOCK
	}
	_, err = fcntl(fd, F_SETFL, flag)
	return err
}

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

// EpollCreate creates an epoll instance. Linux ignores a positive size.
func EpollCreate(size int) (fd int, err error) {
	if size <= 0 {
		return -1, EINVAL
	}
	return EpollCreate1(0)
}

// EpollCreate1 creates an epoll instance with the supplied flags.
//
//go:noescape
func EpollCreate1(flag int) (int, error)

// EpollCtl changes the interest list. The kernel copies the event data.
//
//go:noescape
func EpollCtl(epfd, op, fd int, event *EpollEvent) error

// EpollWait stores at most len(events) ready events.
//
//go:noescape
func EpollWait(epfd int, events []EpollEvent, msec int) (int, error)

// Select reports ready descriptors and updates the supplied sets and timeout.
//
//go:noescape
func Select(nfd int, r, w, e *FdSet, timeout *Timeval) (int, error)

// SetsockoptTimeval configures a socket send or receive timeout.
//
//go:noescape
func SetsockoptTimeval(fd, level, opt int, tv *Timeval) error

// Recvfrom receives a message and, when available, the sender's address.
func Recvfrom(fd int, p []byte, flags int) (int, Sockaddr, error) {
	n, family, sa, err := recvfrom(fd, p, flags)
	if err == nil && family != AF_UNSPEC && sa == nil {
		return n, sa, EAFNOSUPPORT
	}
	return n, sa, err
}

//go:noescape
func recvfrom(fd int, p []byte, flags int) (int, uint32, Sockaddr, error)

// Accept accepts a connection on a listening socket.
func Accept(fd int) (int, Sockaddr, error) {
	return Accept4(fd, 0)
}

// Accept4 accepts a connection with the specified socket flags.
func Accept4(fd, flags int) (int, Sockaddr, error) {
	nfd, size, sa, err := accept4(fd, flags)
	if err != nil {
		return nfd, sa, err
	}
	if size > SizeofSockaddrAny {
		panic("RawSockaddrAny too small")
	}
	if sa == nil {
		Close(nfd)
		return 0, sa, EAFNOSUPPORT
	}
	return nfd, sa, nil
}

// Getsockname returns the local address of a socket.
func Getsockname(fd int) (Sockaddr, error) {
	sa, err := getsockname(fd)
	if err == nil && sa == nil {
		return sa, EAFNOSUPPORT
	}
	return sa, err
}

// Getpeername returns the remote address of a socket.
func Getpeername(fd int) (Sockaddr, error) {
	sa, err := getpeername(fd)
	if err == nil && sa == nil {
		return sa, EAFNOSUPPORT
	}
	return sa, err
}

// A nil address with a nil error denotes an unknown address family.
// The caller must close a newly acquired descriptor in that case.
//
//go:noescape
func accept4(fd, flags int) (int, uint32, Sockaddr, error)

//go:noescape
func getsockname(fd int) (Sockaddr, error)

//go:noescape
func getpeername(fd int) (Sockaddr, error)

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

// Sockaddr is a socket address. Each implementation constructs its
// kernel record and lends it directly to the descriptor operation.
// No untyped address crosses the interface boundary.
type Sockaddr interface {
	sockaddr(fd int, connect bool) error
}

// Bind assigns the local socket address.
func Bind(fd int, sa Sockaddr) error { return sa.sockaddr(fd, false) }

// Connect initiates a connection to the peer.
func Connect(fd int, sa Sockaddr) error { return sa.sockaddr(fd, true) }

// SockaddrInet4 is an IPv4 socket address.
type SockaddrInet4 struct {
	Port int
	Addr [4]byte
	raw  RawSockaddrInet4
}

// SockaddrInet6 is an IPv6 socket address.
type SockaddrInet6 struct {
	Port   int
	ZoneId uint32
	Addr   [16]byte
	raw    RawSockaddrInet6
}

func (sa *SockaddrInet4) sockaddr(fd int, connect bool) error {
	if sa.Port < 0 || sa.Port > 65535 {
		return EINVAL
	}
	sa.raw.Family = AF_INET
	sa.raw.Port = uint16(sa.Port<<8 | sa.Port>>8)
	sa.raw.Addr = sa.Addr

	if connect {
		return connectInet4(fd, &sa.raw)
	}
	return bindInet4(fd, &sa.raw)
}

//go:noescape
func bindInet4(fd int, addr *RawSockaddrInet4) error

//go:noescape
func connectInet4(fd int, addr *RawSockaddrInet4) error

func (sa *SockaddrInet6) sockaddr(fd int, connect bool) error {
	if sa.Port < 0 || sa.Port > 65535 {
		return EINVAL
	}
	sa.raw.Family = AF_INET6
	sa.raw.Port = uint16(sa.Port<<8 | sa.Port>>8)
	sa.raw.Addr = sa.Addr
	sa.raw.Scope_id = sa.ZoneId
	if connect {
		return connectInet6(fd, &sa.raw)
	}
	return bindInet6(fd, &sa.raw)
}

//go:noescape
func bindInet6(fd int, addr *RawSockaddrInet6) error

//go:noescape
func connectInet6(fd int, addr *RawSockaddrInet6) error

// Pipe creates a pipe and stores the read and write descriptors in p.
func Pipe(p []int) error { return Pipe2(p, 0) }

// Pipe2 is like Pipe with additional descriptor flags. As with the
// ordinary Linux wrapper, a failure leaves both elements untouched.
func Pipe2(p []int, flags int) error {
	if len(p) != 2 {
		return EINVAL
	}
	pair, err := pipePair(flags)
	if err == nil {
		p[0] = pair[0]
		p[1] = pair[1]
	}
	return err
}

//go:noescape
func pipePair(flags int) ([2]int, error)

// Seek sets the file offset and returns its new value.
//
//go:noescape
func Seek(fd int, offset int64, whence int) (off int64, err error)

// Ftruncate changes the length of the file.
//
//go:noescape
func Ftruncate(fd int, length int64) error

// Fallocate manipulates the allocation of space within a file.
//
//go:noescape
func Fallocate(fd int, mode uint32, off, length int64) error

// Fsync synchronizes file data and metadata.
//
//go:noescape
func Fsync(fd int) error

// Fdatasync synchronizes file data and the metadata needed to read it.
//
//go:noescape
func Fdatasync(fd int) error

// SyncFileRange controls writeback for a range of the file.
//
//go:noescape
func SyncFileRange(fd int, off, n int64, flags int) error

// Sendfile transfers data from infd to outfd. A non-nil offset replaces
// the input descriptor position and is updated by the kernel.
//
//go:noescape
func Sendfile(outfd, infd int, offset *int64, count int) (written int, err error)

// Splice transfers data between descriptors, at least one of which must
// be a pipe. A pipe has no file offset and requires a nil offset pointer.
//
//go:noescape
func Splice(rfd int, roff *int64, wfd int, woff *int64, length, flags int) (n int64, err error)

// Tee copies data between pipes without consuming it from rfd.
//
//go:noescape
func Tee(rfd, wfd, length, flags int) (n int64, err error)

// Process queries use the kernel result directly, including for values
// that would be interpreted as an errno by an ordinary syscall wrapper.

//go:noescape
func Getpid() int

//go:noescape
func Getppid() int

//go:noescape
func Gettid() int

//go:noescape
func Getuid() int

//go:noescape
func Geteuid() int

//go:noescape
func Getgid() int

//go:noescape
func Getegid() int

// Getpgrp returns the process group ID of the calling process.
func Getpgrp() int {
	pid, _ := Getpgid(0)
	return pid
}

//go:noescape
func Getpgid(pid int) (int, error)

//go:noescape
func Getpriority(which, who int) (int, error)

//go:noescape
func Getrlimit(resource int, rlim *Rlimit) error

//go:noescape
func Getrusage(who int, rusage *Rusage) error

//go:noescape
func Sysinfo(info *Sysinfo_t) error

//go:noescape
func Uname(buf *Utsname) error

//go:noescape
func setrlimit(resource int, rlim *Rlimit) error

// Follow rlimit.go at startup, before any package opens its files.
// The original soft limit is only needed for starting child processes,
// which the checked syscall package does not yet support.
func init() {
	var lim Rlimit
	if err := Getrlimit(RLIMIT_NOFILE, &lim); err == nil && lim.Max > 0 && lim.Cur < lim.Max-1 {
		lim.Cur = lim.Max - 1
		adjustFileLimit(&lim)
		setrlimit(RLIMIT_NOFILE, &lim)
	}
}
