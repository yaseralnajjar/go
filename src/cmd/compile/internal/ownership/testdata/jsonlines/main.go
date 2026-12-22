// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command jsonlines reports the number of valid and invalid JSON records
// in a newline-delimited document on standard input.
package main

import (
	"bytes"
	"encoding/json"
	"syscall"
)

func count() (int, int) {
	buf := make([]byte, 8192)
	// Only records crossing a read boundary need a copy.
	var partial []byte
	valid, invalid := 0, 0
	for {
		n, err := syscall.Read(syscall.Stdin, buf)
		if err != nil {
			return -1, -1
		}
		if n == 0 {
			break
		}
		data := buf[:n]
		for len(data) > 0 {
			i := bytes.IndexByte(data, '\n')
			if i < 0 {
				partial = append(partial, data...)
				break
			}
			var ok bool
			if len(partial) == 0 {
				ok = json.Valid(data[:i])
			} else {
				partial = append(partial, data[:i]...)
				ok = json.Valid(partial)
				partial = partial[:0]
			}
			if ok {
				valid++
			} else {
				invalid++
			}
			data = data[i+1:]
		}
	}
	if len(partial) != 0 {
		if json.Valid(partial) {
			valid++
		} else {
			invalid++
		}
	}
	return valid, invalid
}

func worker(out chan<- int) {
	valid, invalid := count()
	out <- valid
	out <- invalid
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
