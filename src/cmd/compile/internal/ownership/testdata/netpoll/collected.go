// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Echo complete frames and a final partial frame.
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
	total := 0
	for {
		p, err := io.ReadAll(io.LimitReader(f, 1024))
		if err != nil {
			return -4
		}
		if len(p) == 0 {
			break
		}
		n, err := f.Write(p)
		if err != nil || n != len(p) {
			return -5
		}
		total += n
	}
	return total
}
