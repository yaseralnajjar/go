// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcppeek

package main

import (
	"bufio"
	"io"
)

// Each 13-byte frame contains a one-byte routing tag followed by 12 data
// bytes. Only acknowledge complete frames. Stop on a truncated final frame.
func transfer(fd int) int {
	r := bufio.NewReaderSize(descriptor(fd), 64)
	w := bufio.NewWriterSize(descriptor(fd), 32)
	total := 0
	for {
		frame, err := r.Peek(13)
		if err == io.EOF {
			break
		}
		if err != nil || len(frame) != 13 {
			return -4
		}
		tag := frame[0]
		n, discardErr := r.Discard(13)
		if n != 13 || discardErr != nil {
			return -4
		}
		if e := w.WriteByte(tag); e != nil {
			return -5
		}
		total++
	}
	if err := w.Flush(); err != nil {
		return -5
	}
	return total
}
