// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command frames checks fixed-width records with two endpoint bytes.
// Each reader encounters a short final record and two reversed ranges.
package main

import (
	"example.org/check/report"
	"io"
	"strings"
)

func payload(low, high int, data []byte) (n int) {
	defer func() {
		if recover() != nil {
			n = -1
		}
	}()
	return report.Checksum(low, high, data)
}

func scan() int {
	r := strings.NewReader("\x00\x03abc---\x05\x03------\x00\x06123456\x06\x01------\x02\x02------\x00\x03123")
	buf := make([]byte, 8)
	var p report.Progress
	valid, invalid := 0, 0
	for range 6 {
		p.Record(io.ReadFull(r, buf))
		if p.Err != nil {
			if p.Err == io.ErrUnexpectedEOF && p.Total == 45 && p.Last == 5 && invalid == 2 {
				return valid
			}
			return -1
		}
		n := payload(int(buf[0]), int(buf[1]), buf[2:])
		if n < 0 {
			invalid++
			continue
		}
		valid += n
	}
	return -2
}

func worker(done chan<- int) {
	n := 0
	for range 8192 {
		n += scan()
	}
	done <- n
}

func main() {
	c := make(chan int, 4)
	for range 4 {
		go worker(c)
	}
	n := 0
	for range 4 {
		n += <-c
	}
	println(n)
}
