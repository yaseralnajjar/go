// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Echo all bytes on each accepted socket.
package main

import (
	"internal/poll"
	"io"
	"syscall"
	"time"
)

func serve(fd int) int {
	f := &poll.FD{Sysfd: fd, IsStream: true, ZeroReadIsEOF: true}
	if f.Init("tcp", true) != nil {
		syscall.Close(fd)
		return -2
	}
	defer f.Close()
	if f.SetDeadline(time.Now().Add(10*time.Second)) != nil {
		return -3
	}
	p := make([]byte, 32768)
	total := 0
	for {
		n, e := f.Read(p)
		if e == io.EOF {
			break
		}
		if e != nil || n < 0 || n > len(p) {
			return -4
		}
		m, w := f.Write(p[:n])
		if w != nil || m != n {
			return -5
		}
		total += n
	}
	return total
}
