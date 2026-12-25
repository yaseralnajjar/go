// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpdigest

package main

import (
	"bufio"
	"encoding/json"
	"io"

	"github.com/cespare/xxhash/v2"
)

type digest struct {
	Valid, Invalid int
	Sum            uint64
}

// Read a batch of newline-delimited JSON. The client half-closes its
// connection after the last record and reads a single receipt. Borrow
// the token only until the next read and keep one accumulator per peer.
func transfer(fd int) int {
	r := bufio.NewReaderSize(descriptor(fd), 4096)
	var batch digest
	total := 0
	for {
		line, err := r.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return -4
		}
		if len(line) > 0 {
			n, token, splitErr := bufio.ScanLines(line, true)
			if splitErr != nil || n != len(line) {
				return -5
			}
			total += n
			if json.Valid(token) {
				batch.Valid++
				batch.Sum += xxhash.Sum64(token)
			} else {
				batch.Invalid++
			}
		}
		if err == io.EOF {
			break
		}
	}
	if err := json.NewEncoder(descriptor(fd)).Encode(batch); err != nil {
		return -6
	}
	return total
}
