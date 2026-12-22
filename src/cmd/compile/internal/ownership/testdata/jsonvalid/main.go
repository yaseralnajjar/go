// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command jsonvalid validates a single JSON document on standard input.
package main

import (
	"encoding/json"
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

func main() {
	src, err := io.ReadAll(descriptor(syscall.Stdin))
	if err != nil {
		println("jsonvalid: read failed")
		return
	}
	if json.Valid(src) {
		println("valid")
	} else {
		println("invalid")
	}
}
