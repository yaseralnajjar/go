// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command pngsize prints the width and height in a PNG header on stdin.
package main

import (
	"strconv"
	"syscall"

	"example.org/pngsize/header"
)

func main() {
	w, h, ok := header.Size(syscall.Stdin)
	if !ok {
		println("pngsize: invalid or incomplete header")
		return
	}
	var result []byte
	result = strconv.AppendUint(result, uint64(w), 10)
	result = append(result, ' ')
	result = strconv.AppendUint(result, uint64(h), 10)
	result = append(result, '\n')
	write(result)
}

func write(p []byte) {
	for len(p) > 0 {
		n, err := syscall.Write(syscall.Stdout, p)
		if err != nil || n <= 0 || n > len(p) {
			println("pngsize: write failed")
			return
		}
		p = p[n:]
	}
}
