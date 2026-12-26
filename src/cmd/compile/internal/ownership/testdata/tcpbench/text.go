// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcptext

package main

import (
	"bufio"
	"io"
	"unicode/utf8"
)

// Stream valid UTF-8 and normalize malformed input to replacement
// characters. Account for input bytes even when the output expands.
func transfer(fd int) int {
	r := bufio.NewReaderSize(descriptor(fd), 64)
	w := bufio.NewWriterSize(descriptor(fd), 32)
	buf := make([]byte, 0, utf8.UTFMax)
	total := 0
	for {
		ch, size, err := r.ReadRune()
		if err == io.EOF {
			break
		}
		if err != nil {
			return -4
		}
		buf = utf8.AppendRune(buf, ch)
		n, err := w.Write(buf)
		if err != nil || n != len(buf) {
			return -5
		}
		buf = buf[:0]
		total += size
	}
	if err := w.Flush(); err != nil {
		return -5
	}
	return total
}
