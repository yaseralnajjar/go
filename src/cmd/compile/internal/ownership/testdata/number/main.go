// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command number prefixes each line of standard input with its line
// number and a tab. It preserves arbitrary bytes and partial final lines.
package main

import (
	"strconv"
	"syscall"
)

func read(chunks chan<- []byte, done chan<- bool) {
	for {
		b := make([]byte, 32768)
		n, err := syscall.Read(syscall.Stdin, b)
		if err != nil || n == 0 {
			close(chunks)
			done <- err == nil
			return
		}
		chunks <- b[:n]
	}
}

func write(p []byte) bool {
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
	chunks := make(chan []byte, 2)
	done := make(chan bool)
	go read(chunks, done)
	line := uint64(1)
	start := true
	for b := range chunks {
		var out []byte
		for _, c := range b {
			if start {
				out = strconv.AppendUint(out, line, 10)
				out = append(out, '\t')
				line++
			}
			out = append(out, c)
			start = c == '\n'
		}
		if !write(out) {
			println("number: write failed")
			return
		}
	}
	if !<-done {
		println("number: read failed")
	}
}
