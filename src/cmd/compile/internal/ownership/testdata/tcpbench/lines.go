// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcplines

package main

import (
	"bufio"
	"io"
	"syscall"
)

// Forward each fragment before the next read can overwrite its
// storage. Flush before blocking again so a client can wait for a
// reply while keeping its write side open. EOF can still carry data.
func transfer(fd int) int {
	// As on a new net.TCPConn, a short final write must not wait
	// for acknowledgement of the preceding fragment.
	if err := syscall.SetsockoptInt(fd, syscall.IPPROTO_TCP, syscall.TCP_NODELAY, 1); err != nil {
		return -5
	}
	r := bufio.NewReaderSize(descriptor(fd), 64)
	w := bufio.NewWriterSize(descriptor(fd), 32)
	total := 0
	var eof bool
	for w.Flush() == nil {
		if eof {
			return total
		}
		part, err := r.ReadSlice('\n')
		n, writeErr := w.Write(part)
		if writeErr != nil || n != len(part) {
			return -5
		}
		total += n
		eof = err == io.EOF
		if !eof && err != nil && err != bufio.ErrBufferFull {
			return -4
		}
	}
	return -5
}
