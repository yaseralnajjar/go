// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpvectors || tcptelemetry

package main

import (
	"bufio"
	"encoding/json"
	"io"
)

func transfer(fd int) int {
	r := bufio.NewReaderSize(descriptor(fd), 64)
	enc := json.NewEncoder(descriptor(fd))
	const size = 16
	total := 0
	for {
		// Decode directly from the reader's buffer. Only the
		// decoded values survive Discard, which ends the borrow.
		frame, err := r.Peek(size)
		if err == io.EOF {
			return total + len(frame)
		}
		if err != nil || len(frame) != size {
			return -4
		}
		sample := decodeFrame(frame)
		n, err := r.Discard(size)
		if err != nil || n != size {
			return -4
		}
		total += n
		if err := enc.Encode(sample); err != nil {
			return -5
		}
	}
}
