// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command tail writes the final 32 KiB of standard input.
package main

import (
	"io"
	"syscall"
)

const size = 32 << 10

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

func write(p []byte) bool {
	for len(p) > 0 {
		n, err := syscall.Write(syscall.Stdout, p)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n == 0 {
			return false
		}
		p = p[n:]
	}
	return true
}

// A short final read may need bytes from the preceding block.
func writeTail(previous, final []byte) bool {
	if len(final) >= size {
		return write(final[len(final)-size:])
	}
	if len(previous) > len(final) && !write(previous[len(final):]) {
		return false
	}
	return write(final)
}

func main() {
	var last []byte
	for {
		block := make([]byte, 2*size)
		n, err := io.ReadFull(descriptor(syscall.Stdin), block)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			println("tail: read failed")
			return
		}
		if err == nil {
			last = block[size:]
			continue
		}
		if !writeTail(last, block[:n]) {
			println("tail: write failed")
		}
		return
	}
}
