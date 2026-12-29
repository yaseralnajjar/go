// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command logstat classifies the first word of each log line on stdin.
// It reports the number of errors, warnings and other nonempty records.
package main

import (
	"bufio"
	"strconv"
	"syscall"
)

type block struct {
	data [4096]byte
	n    int
}

type totals struct{ errors, warnings, other int }

func (t *totals) record(line []byte) {
	_, level, _ := bufio.ScanWords(line, true)
	switch string(level) {
	case "":
	case "ERROR":
		t.errors++
	case "WARN":
		t.warnings++
	default:
		t.other++
	}
}

func classify(in <-chan *block, out chan<- *totals) {
	t := new(totals)
	var line []byte
	for b := range in {
		for i := range b.data {
			if i == b.n {
				break
			}
			c := b.data[i]
			if c == '\n' {
				t.record(line)
				line = line[:0]
			} else {
				line = append(line, c)
			}
		}
	}
	t.record(line)
	out <- t
}

func main() {
	in := make(chan *block, 4)
	out := make(chan *totals)
	go classify(in, out)
	for b := new(block); ; b = new(block) {
		n, err := syscall.Read(syscall.Stdin, b.data[:])
		if err != nil {
			println("logstat: read failed")
			return
		}
		if n == 0 {
			break
		}
		b.n = n
		in <- b
	}
	close(in)
	t := <-out
	buf := make([]byte, 0, 64)
	buf = strconv.AppendInt(buf, int64(t.errors), 10)
	buf = append(buf, ' ')
	buf = strconv.AppendInt(buf, int64(t.warnings), 10)
	buf = append(buf, ' ')
	buf = strconv.AppendInt(buf, int64(t.other), 10)
	buf = append(buf, '\n')
	if n, err := syscall.Write(syscall.Stdout, buf); err != nil || n != len(buf) {
		println("logstat: write failed")
	}
}
