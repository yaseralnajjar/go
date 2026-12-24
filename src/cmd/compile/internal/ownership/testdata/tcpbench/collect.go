// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpcollect

package main

import (
	"bufio"
	"bytes"
	"io"
)

// Assemble one record before forwarding it. Each new read can overwrite
// the reader's backing store. All saved pieces are private to this record.
func transfer(fd int) int {
	r := bufio.NewReaderSize(descriptor(fd), 64)
	w := bufio.NewWriterSize(descriptor(fd), 32)
	total := 0
	for {
		var parts [][]byte
		eof := false
		for {
			part, err := r.ReadSlice('\n')
			parts = append(parts, bytes.Clone(part))
			if err == nil {
				break
			}
			if err == io.EOF {
				eof = true
				break
			}
			if err != bufio.ErrBufferFull {
				return -4
			}
		}
		var record []byte
		for _, part := range parts {
			record = append(record, part...)
		}
		n, err := w.Write(record)
		if err != nil || n != len(record) {
			return -5
		}
		total += n
		if eof {
			break
		}
	}
	if err := w.Flush(); err != nil {
		return -5
	}
	return total
}
