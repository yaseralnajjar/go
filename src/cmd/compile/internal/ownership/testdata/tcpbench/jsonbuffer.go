// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpjson && tcpbuffered

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
)

// Keep one response buffer per connection. Write the complete receipt
// before the next read, even if the peer has more requests to send.
func transfer(fd int) int {
	r := bufio.NewReaderSize(descriptor(fd), 64)
	var dst bytes.Buffer
	enc := json.NewEncoder(&dst)
	total := 0
	for {
		line, err := r.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return -4
		}
		if len(line) > 0 {
			reply := checkReceipt(line)
			dst.Reset()
			if err := enc.Encode(reply); err != nil {
				return -5
			}
			data := dst.Bytes()
			if _, err := descriptor(fd).Write(data); err != nil {
				return -6
			}
			total += len(line)
		}
		if err == io.EOF {
			return total
		}
	}
}
