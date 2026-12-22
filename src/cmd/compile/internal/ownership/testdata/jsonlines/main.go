// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command jsonlines reports the number of valid and invalid JSON records
// in a newline-delimited document on standard input.
package main

import (
	"bytes"
	"encoding/json"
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

func check(data []byte) (int, int) {
	valid, invalid := 0, 0
	for len(data) > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			i = len(data)
		}
		if json.Valid(data[:i]) {
			valid++
		} else {
			invalid++
		}
		if i == len(data) {
			break
		}
		data = data[i+1:]
	}
	return valid, invalid
}

func worker(out chan<- int) {
	src, err := io.ReadAll(descriptor(syscall.Stdin))
	if err != nil {
		out <- -1
		out <- -1
		return
	}
	good, bad := check(src)
	out <- good
	out <- bad
}

func main() {
	out := make(chan int)
	go worker(out)
	valid, invalid := <-out, <-out
	if valid < 0 {
		println("jsonlines: read failed")
		return
	}
	println(valid, invalid)
}
