// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"internal/poll"
	"io"
	"syscall"
)

// A write to a disconnected stream reports EPIPE. Retain the live
// descriptor for the subsequent EOF and reject reuse after Close.
func main() {
	p, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_NONBLOCK, 0)
	if err != nil {
		return
	}
	f := &poll.FD{Sysfd: p[0], IsStream: true, ZeroReadIsEOF: true}
	if f.Init("unix", true) != nil || syscall.Close(p[1]) != nil {
		return
	}
	b := []byte{42}
	n, e := f.Write(b)
	if n != 0 || e != syscall.EPIPE || e.Error() != "broken pipe" {
		return
	}
	m, r := f.Read(b)
	if m != 0 || r != io.EOF || f.Close() != nil {
		return
	}
	k, w := f.Write(b)
	println(k == 0 && w == poll.ErrNetClosing && b[0] == 42)
}
