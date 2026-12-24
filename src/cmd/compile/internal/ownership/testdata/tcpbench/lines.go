// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcplines

package main

import (
	"bufio"
	"io"
)

// Forward each fragment before the next read can overwrite its
// storage. A full buffer continues the same record. EOF can still
// carry the last bytes of an unterminated line.
func transfer(fd int) int {
	r := bufio.NewReaderSize(descriptor(fd), 64)
	w := bufio.NewWriterSize(descriptor(fd), 32)
	total := 0
	for {
		part, err := r.ReadSlice('\n')
		n, writeErr := w.Write(part)
		if writeErr != nil || n != len(part) {
			return -5
		}
		total += n
		if err == io.EOF {
			break
		}
		if err != nil && err != bufio.ErrBufferFull {
			return -4
		}
	}
	if err := w.Flush(); err != nil {
		return -5
	}
	return total
}
