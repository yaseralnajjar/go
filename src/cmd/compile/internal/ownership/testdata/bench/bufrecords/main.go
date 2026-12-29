// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bufio"
	"io"
	"strings"
)

const (
	first  = "GET /calendar/events?offset=256 HTTP/1.1\r\n"
	last   = "Host: example.org"
	rounds = 32768
)

func consume(input string) int {
	defer func() {
		if recover() != nil {
			println("unexpected panic")
		}
	}()
	r := bufio.NewReaderSize(strings.NewReader(input), 16)
	line, err := r.ReadBytes('\n')
	host, end := r.ReadString('\n')
	if err != nil || end != io.EOF || string(line) != first || host != last {
		return 0
	}
	return len(line) + len(host)
}

func main() {
	total := 0
	for range rounds {
		total += consume(first + last)
	}
	if total == rounds*len(first+last) {
		println("ok")
	}
}
