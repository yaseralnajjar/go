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
	b := make([]byte, 1)
	if f.SetDeadline(time.Now().Add(time.Millisecond)) != nil {
		return
	}
	n, e := f.Read(b)
	if e != poll.ErrDeadlineExceeded || n != 0 {
		return
	}
	z, empty := f.Read(b[:0])
	if z != 0 || empty != nil || f.SetDeadline(time.Time{}) != nil {
		return
	}
	if _, e := syscall.Write(other, []byte{42}); e != nil {
		return
	}
	n, e = f.Read(b)
	println(n == 1 && e == nil && b[0] == 42 && f.Close() == nil)
}
