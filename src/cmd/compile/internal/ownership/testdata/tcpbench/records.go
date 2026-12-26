// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcprecords

package main

import (
	"bufio"
	"io"
)

// Relay complete records, including the final bytes before EOF.
// ReadBytes owns the result even after the reader refills its buffer.
func transfer(fd int) int {
	r := bufio.NewReaderSize(descriptor(fd), 64)
	w := bufio.NewWriterSize(descriptor(fd), 32)
	total := 0
	for {
		record, readErr := r.ReadBytes('\n')
		if readErr != nil && readErr != io.EOF {
			return -4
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
