// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command jsonvalid validates JSON files or one document on standard input.
package main

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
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

func main() {
	if len(os.Args) > 1 {
		for _, path := range os.Args[1:] {
			src, err := os.ReadFile(path)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				println(path, "not found")
			case errors.Is(err, fs.ErrPermission):
				println(path, "permission denied")
			case errors.Is(err, syscall.EISDIR):
				println(path, "is a directory")
			case err != nil:
				println(path, "read failed")
			case json.Valid(src):
				println(path, "valid")
			default:
				println(path, "invalid")
			}
		}
		return
	}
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
