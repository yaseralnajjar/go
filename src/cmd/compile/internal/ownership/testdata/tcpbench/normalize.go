// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpnormalize

package main

import (
	"bufio"
	"encoding/json"
	"io"
	"path"
	"strings"
)

// Normalize line-delimited URL paths. A request can span many reads.
// The response must own its bytes until the encoder finishes writing.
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
			clean := path.Clean(name)
			if err := enc.Encode(clean); err != nil {
				return -5
			}
			total += len(line)
		}
		if err == io.EOF {
			return total
		}
	}
}
