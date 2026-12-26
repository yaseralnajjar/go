// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcplatin1

package main

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"
)

// Convert LF-delimited ISO-8859-1 records to JSON strings. An empty
// record has a terminator. An unterminated final record need not.
func transfer(fd int) int {
	r := bufio.NewReaderSize(descriptor(fd), 64)
	enc := json.NewEncoder(descriptor(fd))
	var line strings.Builder
	total := 0
	for {
		c, err := r.ReadByte()
		if err != nil && err != io.EOF {
			return -4
		}
		if err == nil {
			total++
			if c != '\n' {
				line.WriteRune(rune(c))
				continue
			}
		} else if line.Len() == 0 {
			return total
		}
		text := line.String()
		if err := enc.Encode(text); err != nil {
			return -5
		}
		if err == io.EOF {
			return total
		}
		line.Reset()
	}
}
