// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"internal/poll"
	"syscall"
	"time"
)

func main() {
	p, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_NONBLOCK, 0)
	if err != nil {
		return
	}
	f := &poll.FD{Sysfd: p[0], IsStream: true, ZeroReadIsEOF: true}
	if f.Init("unix", true) != nil {
		return
	}
	other := p[1]
	defer syscall.Close(other)
	if syscall.SetsockoptInt(p[0], syscall.SOL_SOCKET, syscall.SO_SNDBUF, 4096) != nil {
		return
	}
	writes := make(chan bool)
	reads := make(chan bool)
	go func() {
		b := make([]byte, 1<<20)
		n, e := f.Write(b)
		writes <- n > 0 && n < len(b) && e == poll.ErrDeadlineExceeded
	}()
	go func() {
		b := make([]byte, 1)
		n, e := f.Read(b)
		reads <- n == 0 && e == poll.ErrDeadlineExceeded
	}()
	time.Sleep(time.Millisecond)
	if f.SetReadDeadline(time.Now().Add(-time.Second)) != nil {
		return
	}
	expired := <-reads
	if !expired || f.SetReadDeadline(time.Time{}) != nil {
		return
	}
	if f.SetWriteDeadline(time.Now().Add(time.Millisecond)) != nil {
		return
	}
	partial := <-writes
	if !partial {
		return
	}

	// Closing must also unblock readers queued behind the active reader.
	for range 4 {
		go func() {
			b := make([]byte, 1)
			n, e := f.Read(b)
			reads <- n == 0 && e == poll.ErrNetClosing
		}()
	}
	time.Sleep(time.Millisecond)
	ok := f.Close() == nil
	for range 4 {
		v := <-reads
		ok = ok && v
	}
	println(ok && f.Close() == poll.ErrNetClosing && f.SetDeadline(time.Time{}) == poll.ErrNetClosing)
}
