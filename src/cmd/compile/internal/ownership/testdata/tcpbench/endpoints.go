// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpendpoints

package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"strings"
)

// Normalize line-delimited network endpoints. An invalid endpoint
// gets an empty JSON string. A valid one always contains a colon.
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
			raw := string(line)
			name := strings.TrimSuffix(raw, "\n")
			host, port, parseErr := net.SplitHostPort(name)
			if parseErr != nil {
				if err := enc.Encode(""); err != nil {
					return -5
				}
			} else {
				addr := net.JoinHostPort(host, port)
				if err := enc.Encode(addr); err != nil {
					return -5
				}
			}
			total += len(line)
		}
		if err == io.EOF {
			return total
		}
	}
}
