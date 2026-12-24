// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Quote a stream of request lines for a single-line log. Include
// escaped, non-ASCII and malformed bytes in the output checksum.
package main

import (
	"bufio"
	"strconv"
	"strings"
)

const lines = "GET /items?page=4 HTTP/1.1\r\n" +
	"POST /café HTTP/1.1\r\n" +
	"GET /search?q=\"a\\b\" HTTP/1.1\r\n" +
	"GET /\xff\x00 HTTP/1.1\r\n"

func format(s string) string {
	if len(s) > 8192 {
		return "oversize"
	}
	return "request=" + strconv.QuoteToASCII(s)
}

func scan(s string, h uint64) uint64 {
	r := bufio.NewReader(strings.NewReader(s))
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return h
		}
		record := format(line)
		for i := 0; i < len(record); i++ {
			h = h*1099511628211 ^ uint64(record[i])
		}
	}
}

func main() {
	var h uint64
	for range 8192 {
		h = scan(lines, h)
	}
	if h == 1061490016556793856 {
		println("ok")
	}
}
