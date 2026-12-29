// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command comm compares two bytewise-sorted streams from stdin and
// descriptor 3. Its tab-separated columns contain lines unique to the
// first stream, unique to the second and common to both, respectively.
//
//	comm <left 3<right
package main

import (
	"bytes"
	"syscall"
)

func readLines(fd int, lines chan<- []byte, done chan<- bool) {
	defer close(lines)
	block := make([]byte, 32768)
	var line []byte
	for {
		n, err := syscall.Read(fd, block)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			done <- false
			return
		}
		if n == 0 {
			if len(line) != 0 {
				lines <- line
			}
			done <- true
			return
		}
		for _, c := range block[:n] {
			if c == '\n' {
				lines <- line
				line = nil
			} else {
				line = append(line, c)
			}
		}
	}
}

func write(p []byte) bool {
	for len(p) > 0 {
		n, err := syscall.Write(syscall.Stdout, p)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n == 0 {
			println("comm: write failed")
			return false
		}
		p = p[n:]
	}
	return true
}

func main() {
	left := make(chan []byte, 8)
	right := make(chan []byte, 8)
	done := make(chan bool, 2)
	go readLines(0, left, done)
	go readLines(3, right, done)
	a, okA := <-left
	b, okB := <-right
	var output []byte
	for okA || okB {
		order := 0
		switch {
		case !okA:
			order = 1
		case !okB:
			order = -1
		default:
			order = bytes.Compare(a, b)
		}
		switch {
		case order < 0:
			output = append(output, a...)
		case order > 0:
			output = append(output, '\t')
			output = append(output, b...)
		default:
			output = append(output, '\t', '\t')
			output = append(output, a...)
		}
		output = append(output, '\n')
		if len(output) >= 32768 {
			if !write(output) {
				return
			}
			output = output[:0]
		}
		if order <= 0 {
			a, okA = <-left
		}
		if order >= 0 {
			b, okB = <-right
		}
	}
	if !write(output) {
		return
	}
	first, second := <-done, <-done
	if !first || !second {
		println("comm: read failed")
	}
}
