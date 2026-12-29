// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command streamcmp compares standard input and descriptor 3 concurrently.
// It prints the first differing byte and line, counting from one.
//
//	streamcmp <first 3<second
package main

import (
	"io"
	"syscall"
)

type descriptor int

func (fd descriptor) Read(p []byte) (int, error) {
	n, err := syscall.Read(int(fd), p)
	if err != nil {
		return 0, err
	}
	if n == 0 && len(p) > 0 {
		return 0, io.EOF
	}
	return n, nil
}

func read(result chan<- []byte, ok chan<- bool) {
	data, err := io.ReadAll(descriptor(3))
	result <- data
	ok <- err == nil
}

func compare(a, b []byte) {
	line := 1
	for i, x := range a {
		if i >= len(b) || x != b[i] {
			println("byte", i+1, "line", line)
			return
		}
		if x == '\n' {
			line++
		}
	}
	if len(a) != len(b) {
		println("byte", len(a)+1, "line", line)
		return
	}
	println("equal")
}

func main() {
	result := make(chan []byte)
	ok := make(chan bool)
	go read(result, ok)
	a, err := io.ReadAll(descriptor(syscall.Stdin))
	b := <-result
	success := <-ok
	if err != nil || !success {
		println("read failed")
		return
	}
	compare(a, b)
}
