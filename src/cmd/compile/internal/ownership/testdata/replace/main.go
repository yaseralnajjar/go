// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command replace replaces all non-overlapping occurrences of a byte string
// in standard input. It buffers the input so matches can span reads.
package main

import (
	"bytes"
	"io"
	"os"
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

func main() {
	if len(os.Args) != 3 {
		println("usage: replace old new")
		return
	}
	src, err := io.ReadAll(descriptor(syscall.Stdin))
	if err != nil {
		println("replace: read failed")
		return
	}
	from, to := os.Args[1], os.Args[2]
	old := []byte(from)
	next := []byte(to)
	dst := bytes.ReplaceAll(src, old, next)
	if !write(dst) {
		println("replace: write failed")
	}
}
