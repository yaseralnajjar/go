// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"io"
	"syscall"
)

type file int

func (f file) Read(p []byte) (int, error) {
	n, err := syscall.Read(int(f), p)
	if err != nil {
		return 0, err
	}
	if n == 0 && len(p) > 0 {
		return 0, io.EOF
	}
	return n, nil
}

func (f file) Write(p []byte) (int, error) {
	n, err := syscall.Write(int(f), p)
	if n < 0 {
		return 0, err
	}
	return n, err
}

func main() {
	n, err := io.Copy(file(1), file(-1))
	if n == 0 && err == syscall.EBADF {
		println("ok")
	}
}
