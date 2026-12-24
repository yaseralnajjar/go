// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpbuffered

package main

import (
	"bufio"
	"io"
	"syscall"
)

// A descriptor adapts the socket calls to the io.Reader and io.Writer
// contracts. A failed syscall can return -1. Neither interface can.
type descriptor int

func (fd descriptor) Read(p []byte) (int, error) {
	for {
		n, err := syscall.Read(int(fd), p)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n == 0 && len(p) > 0 {
			return 0, io.EOF
		}
		return n, nil
	}
}

func (fd descriptor) Write(p []byte) (int, error) {
	for {
		n, err := syscall.Write(int(fd), p)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n < len(p) {
			return n, io.ErrShortWrite
		}
		return n, nil
	}
}

// Each connection owns both buffers. Exercise a short read, an exact
// fill and a write that straddles the boundary in the same stream.
func transfer(fd int) int {
	r := bufio.NewReaderSize(descriptor(fd), 8192)
	w := bufio.NewWriterSize(descriptor(fd), 4096)
	p := make([]byte, bufferSize)
	total := 0
	for {
		n, err := r.Read(p)
		if n > 0 {
			total += payloadSize(p[:n])
			if _, e := w.Write(p[:n]); e != nil {
				return -5
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return -4
		}
	}
	if err := w.Flush(); err != nil {
		return -5
	}
	return total
}
