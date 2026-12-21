// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command streamwc counts lines, words and bytes on standard input
// using the whitespace rules of the C locale.
package main

import (
	"strconv"
	"syscall"
)

type block struct {
	data [4096]byte
	n    int
}

func count(in <-chan *block, out chan<- int) {
	lines, words, size := 0, 0, 0
	space := true
	for b := range in {
		size += b.n
		for i := range b.data {
			if i == b.n {
				break
			}
			c := b.data[i]
			if c == '\n' {
				lines++
			}
			next := c == ' ' || c >= '\t' && c <= '\r'
			if space && !next {
				words++
			}
			space = next
		}
	}
	out <- lines
	out <- words
	out <- size
}

func main() {
	in := make(chan *block, 4)
	out := make(chan int)
	go count(in, out)

	for b := new(block); ; b = new(block) {
		n, err := syscall.Read(syscall.Stdin, b.data[:])
		if err != nil {
			println("streamwc: read failed")
			return
		}
		if n == 0 {
			break
		}
		b.n = n
		in <- b
	}
	close(in)

	lines := <-out
	words := <-out
	size := <-out
	buf := make([]byte, 0, 64)
	buf = strconv.AppendInt(buf, int64(lines), 10)
	buf = append(buf, ' ')
	buf = strconv.AppendInt(buf, int64(words), 10)
	buf = append(buf, ' ')
	buf = strconv.AppendInt(buf, int64(size), 10)
	buf = append(buf, '\n')
	n, err := syscall.Write(syscall.Stdout, buf)
	if err != nil || n != len(buf) {
		println("streamwc: write failed")
	}
}
