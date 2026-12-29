// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command filelines reports the newline and byte counts of each file.
package main

import (
	"bytes"
	"os"
	"syscall"
)

func count(path string) (int, int64, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return 0, 0, err
	}
	defer syscall.Close(fd)
	buf := make([]byte, 32768)
	sep := []byte{'\n'}
	lines := 0
	var size int64
	for {
		n, e := syscall.Read(fd, buf)
		if e == syscall.EINTR {
			continue
		}
		if e != nil {
			return lines, size, e
		}
		if n == 0 {
			return lines, size, nil
		}
		size += int64(n)
		lines += bytes.Count(buf[:n], sep)
	}
}

func main() {
	for i, path := range os.Args {
		if i == 0 {
			continue
		}
		lines, size, err := count(path)
		if err != nil {
			println(path, err.Error())
			continue
		}
		println(lines, size, path)
	}
}
