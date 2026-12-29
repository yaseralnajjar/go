// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command streammux combines two binary streams without waiting for EOF.
// Each frame starts with "A <length>\n" or "B <length>\n" followed by
// exactly that many bytes. Frame order is preserved within each input.
//
//	streammux <first 3<second >combined
package main

import (
	"strconv"
	"syscall"
)

func read(fd int, out chan<- []byte) {
	defer close(out)
	for {
		b := make([]byte, 32768)
		n, err := syscall.Read(fd, b)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			out <- nil
			return
		}
		if n == 0 {
			return
		}
		out <- b[:n]
	}
}

func write(p []byte) bool {
	for len(p) > 0 {
		n, err := syscall.Write(syscall.Stdout, p)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n == 0 {
			println("streammux: write failed")
			return false
		}
		p = p[n:]
	}
	return true
}

func frame(src byte, b []byte) bool {
	if b == nil {
		println("streammux: read failed")
		return false
	}
	var header []byte
	header = append(header, src, ' ')
	header = strconv.AppendInt(header, int64(len(b)), 10)
	header = append(header, '\n')
	return write(header) && write(b)
}

func drain(src byte, in <-chan []byte) {
	for p := range in {
		if !frame(src, p) {
			return
		}
	}
}

func main() {
	a := make(chan []byte, 2)
	b := make(chan []byte, 2)
	go read(0, a)
	go read(3, b)
	for {
		var data []byte
		var src byte
		var ok bool
		select {
		case data, ok = <-a:
			if !ok {
				drain('B', b)
				return
			}
			src = 'A'
		case data, ok = <-b:
			if !ok {
				drain('A', a)
				return
			}
			src = 'B'
		}
		if !frame(src, data) {
			return
		}
	}
}
