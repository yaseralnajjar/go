// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpbuffered && !tcppeek && !tcplines && !tcpcollect && !tcprecords && !tcpjson && !tcpdigest && !tcptext

package main

import (
	"bufio"
	"io"
)

// Each connection owns both buffers. Exercise a short read, an exact
// fill and a write that straddles the boundary in the same stream.
func transfer(fd int) int {
	r := bufio.NewReaderSize(descriptor(fd), 8192)
	w := bufio.NewWriterSize(descriptor(fd), 4096)
	p := make([]byte, bufferSize)
	total := 0
	for {
		n, err := r.Read(p)
		if n > 0 {
			total += payloadSize(p[:n])
			if _, e := w.Write(p[:n]); e != nil {
				return -5
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return -4
		}
	}
	if err := w.Flush(); err != nil {
		return -5
	}
	return total
}
