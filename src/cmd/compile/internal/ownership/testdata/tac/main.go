// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command tac writes newline-delimited records in reverse order.
package main

import (
	"io"
	"syscall"
)

type descriptor int

func (fd descriptor) Read(p []byte) (int, error) {
	n, err := syscall.Read(int(fd), p)
	if err != nil {
		return 0, err
	}
	if n == 0 && len(p) > 0 {
		return 0, io.EOF
	}
	return n, nil
}

func write(p []byte) bool {
	for len(p) > 0 {
		n, err := syscall.Write(syscall.Stdout, p)
		if err != nil || n == 0 {
			return false
		}
		p = p[n:]
	}
	return true
}

func reverse(data []byte) bool {
	for end := len(data); end > 0; {
		start := end - 1
		for start > 0 && data[start-1] != '\n' {
			start--
		}
		if !write(data[start:end]) {
			return false
		}
		end = start
	}
	return true
}

func main() {
	data, err := io.ReadAll(descriptor(syscall.Stdin))
	if err != nil {
		println("tac: read failed")
		return
	}
	if !reverse(data) {
		println("tac: write failed")
	}
}
