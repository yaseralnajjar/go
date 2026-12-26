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

// Read one record. ReadSlice can overwrite the previous fragment,
// so the returned collection owns a copy of every piece.
func fragments(r *bufio.Reader) ([][]byte, error) {
	var parts [][]byte
	var err error
	for {
		part, e := r.ReadSlice('\n')
		parts = append(parts, bytes.Clone(part))
		if e != bufio.ErrBufferFull {
			err = e
			break
		}
	}
	return parts, err
}

func transfer(fd int) int {
	r := bufio.NewReaderSize(descriptor(fd), 64)
	w := bufio.NewWriterSize(descriptor(fd), 32)
	total := 0
	for {
		parts, readErr := fragments(r)
		if readErr != nil && readErr != io.EOF {
			return -4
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
		if readErr == io.EOF {
			break
		}
	}
	if err := w.Flush(); err != nil {
		return -5
	}
	return total
}
