// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package poll supports nonblocking I/O in the ownership scheduler.
package poll

import (
	"errors"
	"io"
	"sync"
	"syscall"
	"time"
)

//go:noescape
func standardPollable(fd int) bool

//go:noescape
func pollTicket() uint64

//go:noescape
func pollWait(fd, mode int, ns int64, ticket uint64) int

//go:noescape
func pollNotify(fd, mode int)

// These operations borrow p for a single nonblocking stream transfer.
// Readiness, deadlines and the descriptor reference stay with FD.
//
//go:noescape
func RecvStream(fd int, p []byte) (int, error)

//go:noescape
func SendStream(fd int, p []byte) (int, error)

var ErrNetClosing = errors.New("use of closed network connection")
var ErrFileClosing = errors.New("use of closed file")
var ErrNoDeadline = errors.New("file type does not support deadline")
var ErrDeadlineExceeded = errors.New("i/o timeout")
var ErrNotPollable = errors.New("not pollable")

// FD serializes readers and writers independently. Sysfd, IsStream
// and ZeroReadIsEOF must be set before Init and remain immutable.
type FD struct {
	Sysfd                   int
	IsStream, ZeroReadIsEOF bool

	mu                       sync.Mutex
	closed, isFile, pollable bool
	rd, wd                   time.Time
	busy                     int
	waiting                  bool
}

// Init publishes the descriptor mode. As with the native poller,
// the caller must set pollable descriptors nonblocking before Init.
func (f *FD) Init(network string, pollable bool) error {
	file := network == "file"
	f.mu.Lock()
	f.isFile = file
	f.pollable = pollable
	f.mu.Unlock()
	return nil
}

func (f *FD) closing() error {
	f.mu.Lock()
	file := f.isFile
	f.mu.Unlock()
	if file {
		return ErrFileClosing
	}
	return ErrNetClosing
}

const (
	readLock = 1 << iota
	writeLock
)

// Retain the descriptor while the kernel or scheduler borrows it.
// Only one call in each direction may be active. Never park while
// holding the mutex. Control notifications carry no buffer pointers.
func (f *FD) acquire(bit int) error {
	for {
		ticket := pollTicket()
		f.mu.Lock()
		closed := f.closed
		fd := f.Sysfd
		busy := f.busy&bit != 0
		if !closed {
			if busy {
				f.waiting = true
			} else {
				f.busy |= bit
			}
		}
		f.mu.Unlock()
		if closed {
			return f.closing()
		}
		if !busy {
			return nil
		}
		pollWait(fd, 'c', 0, ticket)
	}
}

func (f *FD) release(bit int) {
	f.mu.Lock()
	f.busy &^= bit
	fd, wake := f.Sysfd, f.waiting
	f.waiting = false
	destroy := f.closed && !f.pollable && f.busy == 0
	f.mu.Unlock()
	if wake {
		pollNotify(fd, 'c')
	}
	if destroy {
		syscall.Close(fd)
	}
}

func (f *FD) Close() error {
	f.mu.Lock()
	old := f.closed
	f.closed = true
	fd, managed := f.Sysfd, f.pollable
	busy := f.busy != 0
	f.mu.Unlock()
	if old {
		return f.closing()
	}
	if busy {
		pollNotify(fd, 'x')
		if !managed {
			// An uninterruptible operation owns the last close.
			return nil
		}
		for {
			ticket := pollTicket()
			f.mu.Lock()
			active := f.busy != 0
			if active {
				f.waiting = true
			}
			f.mu.Unlock()
			if !active {
				break
			}
			pollWait(fd, 'c', 0, ticket)
		}
	}
	return syscall.Close(fd)
}

func (f *FD) SetDeadline(t time.Time) error      { return f.setDeadline(t, 'r'+'w') }
func (f *FD) SetReadDeadline(t time.Time) error  { return f.setDeadline(t, 'r') }
func (f *FD) SetWriteDeadline(t time.Time) error { return f.setDeadline(t, 'w') }

func (f *FD) setDeadline(t time.Time, mode int) error {
	f.mu.Lock()
	closed, managed, fd := f.closed, f.pollable, f.Sysfd
	wake := f.busy != 0
	if !closed && managed {
		if mode != 'w' {
			f.rd = t
		}
		if mode != 'r' {
			f.wd = t
		}
	}
	f.mu.Unlock()
	if closed {
		return f.closing()
	}
	if !managed {
		return ErrNoDeadline
	}
	if wake {
		pollNotify(fd, mode)
	}
	return nil
}

// After EAGAIN, wait for a hint and refresh the state before retrying.
// Close or a new deadline may have won the race with readiness.
func (f *FD) prepare(mode int, wait bool) (int, error) {
	for {
		ticket := pollTicket()
		f.mu.Lock()
		closed, managed, fd := f.closed, f.pollable, f.Sysfd
		d := f.rd
		if mode == 'w' {
			d = f.wd
		}
		f.mu.Unlock()
		if closed {
			return -1, f.closing()
		}
		var ns int64
		if !d.IsZero() {
			ns = int64(time.Until(d))
			if ns <= 0 {
				return -1, ErrDeadlineExceeded
			}
		}
		if !wait {
			return fd, nil
		}
		if !managed {
			return -1, ErrNotPollable
		}
		status := pollWait(fd, mode, ns, ticket)
		if status != 0 {
			return -1, ErrNotPollable
		}
		wait = false
	}
}

// Accept holds the read side through both the system call and any
// readiness wait. Close can wake the waiter without reusing its fd.
func (f *FD) Accept() (int, syscall.Sockaddr, string, error) {
	if err := f.acquire(readLock); err != nil {
		return -1, nil, "", err
	}
	defer f.release(readLock)
	f.mu.Lock()
	managed := f.pollable
	f.mu.Unlock()
	wait := false
	for {
		fd, err := f.prepare('r', wait)
		if err != nil {
			if wait {
				return -1, nil, "accept4", err
			}
			return -1, nil, "", err
		}
		n, sa, e := syscall.Accept4(fd, syscall.SOCK_NONBLOCK|syscall.SOCK_CLOEXEC)
		if e == nil {
			return n, sa, "", nil
		}
		if e == syscall.EINTR || e == syscall.ECONNABORTED {
			wait = false
			continue
		}
		if managed && e == syscall.EAGAIN {
			wait = true
			continue
		}
		return -1, nil, "accept4", e
	}
}

// Keep individual stream operations below the Linux transfer limit.
const maxRW = 1 << 30

func (f *FD) read(fd int, p []byte, socket bool) (int, error) {
	if socket {
		return RecvStream(fd, p)
	}
	return syscall.Read(fd, p)
}

func (f *FD) Read(p []byte) (int, error) {
	if err := f.acquire(readLock); err != nil {
		return 0, err
	}
	defer f.release(readLock)
	f.mu.Lock()
	managed := f.pollable
	eof := f.ZeroReadIsEOF
	stream := f.IsStream
	socket := managed && stream && !f.isFile
	f.mu.Unlock()
	if len(p) == 0 {
		return 0, nil
	}
	if stream && len(p) > maxRW {
		p = p[:maxRW]
	}
	wait := false
	for {
		fd, err := f.prepare('r', wait)
		if err != nil {
			return 0, err
		}
		n, e := f.read(fd, p, socket)
		if e == syscall.EINTR {
			wait = false
			continue
		}
		if managed && e == syscall.EAGAIN {
			wait = true
			continue
		}
		if e != nil {
			return 0, e
		}
		if n == 0 && eof {
			return 0, io.EOF
		}
		return n, nil
	}
}

func (f *FD) write(fd int, p []byte, stream, socket bool) (int, error) {
	if stream && len(p) > maxRW {
		p = p[:maxRW]
	}
	if socket {
		return SendStream(fd, p)
	}
	return syscall.Write(fd, p)
}

func (f *FD) Write(p []byte) (int, error) {
	if err := f.acquire(writeLock); err != nil {
		return 0, err
	}
	defer f.release(writeLock)
	f.mu.Lock()
	managed := f.pollable
	stream := f.IsStream
	socket := managed && stream && !f.isFile
	f.mu.Unlock()
	total := 0
	wait := false
	for {
		fd, err := f.prepare('w', wait)
		if err != nil {
			return total, err
		}
		n, e := f.write(fd, p, stream, socket)
		if e == syscall.EINTR {
			wait = false
			continue
		}
		if managed && e == syscall.EAGAIN {
			wait = true
			continue
		}
		if e != nil {
			return total, e
		}
		total += n
		if n == len(p) {
			return total, nil
		}
		if n <= 0 || n > len(p) {
			return total, io.ErrUnexpectedEOF
		}
		p = p[n:]
		wait = false
	}
}

// The standard streams outlive every caller. Keep just their direction
// locks in process storage. No buffer or waiter address escapes into
// the shared state. Each descriptor has two bits, as in FD.busy.
var (
	standardMu                    sync.Mutex
	standardBusy, standardWaiting int
)

func acquireStandard(fd, bit int) {
	for {
		ticket := pollTicket()
		standardMu.Lock()
		busy := standardBusy&bit != 0
		if busy {
			standardWaiting |= bit
		} else {
			standardBusy |= bit
		}
		standardMu.Unlock()
		if !busy {
			return
		}
		pollWait(fd, 'c', 0, ticket)
	}
}

func releaseStandard(fd, bit int) {
	standardMu.Lock()
	standardBusy &^= bit
	wake := standardWaiting&bit != 0
	standardWaiting &^= bit
	standardMu.Unlock()
	if wake {
		pollNotify(fd, 'c')
	}
}

// ReadStandard reads a nonempty buffer from descriptor 0, 1 or 2.
// The standard streams have no pending close or deadline. Wait for
// readiness only when an inherited nonblocking descriptor needs it.
func ReadStandard(fd int, p []byte) (int, error) {
	bit := readLock << uint(2*fd)
	acquireStandard(fd, bit)
	defer releaseStandard(fd, bit)
	if len(p) > maxRW {
		p = p[:maxRW]
	}
	for {
		n, err := syscall.Read(fd, p)
		if err == syscall.EINTR {
			continue
		}
		if err == syscall.EAGAIN && standardPollable(fd) {
			if pollWait(fd, 'r', 0, pollTicket()) != 0 {
				return 0, ErrNotPollable
			}
			continue
		}
		if err != nil {
			return 0, err
		}
		if n == 0 {
			return 0, io.EOF
		}
		return n, nil
	}
}

// WriteStandard keeps a single logical write serialized across partial
// transfers. A reader of the same descriptor can still make progress.
func WriteStandard(fd int, p []byte) (int, error) {
	if uint(fd) > 2 {
		return 0, syscall.EBADF
	}
	bit := writeLock << uint(2*fd)
	acquireStandard(fd, bit)
	defer releaseStandard(fd, bit)
	f := &FD{Sysfd: fd, IsStream: true, ZeroReadIsEOF: true}
	f.Init("file", standardPollable(fd))
	return f.Write(p)
}
