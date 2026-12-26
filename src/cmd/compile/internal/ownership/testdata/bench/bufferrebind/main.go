// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bufio"
	"strings"
)

const (
	first  = "GET /calendar HTTP/1.1\r\n"
	second = "POST /entries HTTP/1.1\r\n"
	rounds = 32768
)

// Switch inputs with unread data still buffered. Reading a line from
// the previous connection would produce a different request.
func requests() int {
	r := bufio.NewReader(strings.NewReader(first + "Host: calendar.example\r\n"))
	a, err := r.ReadString('\n')
	if err != nil || a != first {
		return 0
	}
	r.Reset(strings.NewReader(second + "Host: entries.example\r\n"))
	b, err := r.ReadString('\n')
	if err != nil || b != second {
		return 0
	}
	return len(a) + len(b)
}

func main() {
	total := 0
	for range rounds {
		total += requests()
	}
	if total == rounds*len(first+second) {
		println("ok")
	}
}
