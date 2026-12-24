// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpjson

package main

import (
	"bufio"
	"encoding/json"
	"io"
)

type receipt struct {
	Bytes int  `json:"bytes"`
	Valid bool `json:"valid"`
}

// Each request is one line. A partial final line still gets a receipt.
// Count bytes consumed so the handler totals cover invalid input too.
func transfer(fd int) int {
	r := bufio.NewReaderSize(descriptor(fd), 64)
	enc := json.NewEncoder(descriptor(fd))
	total := 0
	for {
		line, err := r.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return -4
		}
		if len(line) > 0 {
			reply := receipt{len(line), json.Valid(line)}
			if err := enc.Encode(reply); err != nil {
				return -5
			}
			total += len(line)
		}
		if err == io.EOF {
			return total
		}
	}
}
