// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command csvstat prints the number of rows and columns of a CSV
// stream on standard input, including the header if present.
package main

import (
	"strconv"
	"syscall"

	"example.org/csvstat/csv"
)

func writeAll(p []byte) bool {
	for len(p) > 0 {
		n, err := syscall.Write(syscall.Stdout, p)
		if err != nil || n == 0 {
			return false
		}
		p = p[n:]
	}
	return true
}

func main() {
	var count csv.Counter
	buf := make([]byte, 4096)
	for {
		n, err := syscall.Read(syscall.Stdin, buf)
		if err != nil {
			println("csvstat: read failed")
			return
		}
		if n == 0 {
			break
		}
		if !count.Feed(buf[:n]) {
			println("csvstat: invalid CSV")
			return
		}
	}
	rows, columns, ok := count.Finish()
	if !ok {
		println("csvstat: invalid CSV")
		return
	}
	line := make([]byte, 0, 42)
	line = strconv.AppendUint(line, rows, 10)
	line = append(line, ' ')
	line = strconv.AppendUint(line, columns, 10)
	line = append(line, '\n')
	if !writeAll(line) {
		println("csvstat: write failed")
	}
}
