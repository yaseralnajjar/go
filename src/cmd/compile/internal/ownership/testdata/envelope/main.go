// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command envelope removes an mbox envelope line from a single mail message.
package main

import (
	"bytes"
	"io"
	"slices"
	"syscall"
)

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

func message(data []byte) bool {
	if bytes.HasPrefix(data, []byte("From ")) {
		end := bytes.IndexByte(data, '\n') + 1
		if end > 0 && end <= len(data) {
			data = slices.Delete(data, 0, end)
			return write(data)
		}
	}
	return write(data)
}

func main() {
	data, err := io.ReadAll(descriptor(syscall.Stdin))
	if err != nil {
		println("envelope: read failed")
		return
	}
	if !message(data) {
		println("envelope: write failed")
	}
}
