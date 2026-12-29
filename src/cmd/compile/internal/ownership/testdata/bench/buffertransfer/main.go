// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bufio"
	"strings"
)

const (
	request = "GET /calendar HTTP/1.1\r\nHost: calendar.example\r\n\r\n"
	rounds  = 32768
)

// Validate the first byte of each transfer at the destination.
type sink byte

func (s sink) Write(p []byte) (int, error) {
	if len(p) == 0 || p[0] != byte(s) {
		return 0, nil
	}
	return len(p), nil
}

// Read a leading byte, send it through the paired writer, then
// forward the unread part through the reader's optional protocol.
func transfer() int {
	r := bufio.NewReader(strings.NewReader(request))
	w := bufio.NewWriter(sink('G'))
	rw := bufio.NewReadWriter(r, w)
	first, err := rw.ReadByte()
	if err != nil || rw.WriteByte(first) != nil || rw.Flush() != nil {
		return 0
	}
	n, err := rw.WriteTo(sink('E'))
	if err != nil {
		return 0
	}
	return 1 + int(n)
}
func main() {
	total := 0
	for range rounds {
		total += transfer()
	}
	if total == rounds*len(request) {
		println("ok")
	}
}
