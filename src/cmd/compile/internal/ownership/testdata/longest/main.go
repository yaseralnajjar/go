// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command longest writes the first longest input line, comparing byte
// lengths without the line terminator. It accepts an unterminated final line.
package main

import "syscall"

func write(p []byte) bool {
	for len(p) > 0 {
		n, err := syscall.Write(syscall.Stdout, p)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n == 0 {
			return false
		}
		p = p[n:]
	}
	return true
}

func main() {
	block := make([]byte, 32768)
	var line, best []byte
	seen := false
	for {
		n, err := syscall.Read(syscall.Stdin, block)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			println("longest: read failed")
			return
		}
		if n == 0 {
			break
		}
		for _, c := range block[:n] {
			if c != '\n' {
				line = append(line, c)
				continue
			}
			if len(line) > len(best) {
				next := make([]byte, len(line))
				copy(next, line)
				best = next
			}
			seen = true
			line = line[:0]
		}
	}
	if len(line) > len(best) {
		if !write(line) {
			println("longest: write failed")
			return
		}
	} else if seen {
		if !write(best) {
			println("longest: write failed")
			return
		}
	} else {
		return
	}
	if !write([]byte{'\n'}) {
		println("longest: write failed")
	}
}
