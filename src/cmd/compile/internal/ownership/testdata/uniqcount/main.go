// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command uniqcount counts consecutive equal lines on standard input.
package main

import (
	"bytes"
	"strconv"
	"syscall"
)

type line struct {
	text  []byte
	count uint64
}

func writeAll(p []byte) bool {
	for len(p) > 0 {
		n, err := syscall.Write(syscall.Stdout, p)
		if err != nil || n == 0 {
			return false
		}
		p = p[n:]
	}
	return true
}

func emit(text []byte, count uint64) bool {
	prefix := make([]byte, 0, 24)
	prefix = strconv.AppendUint(prefix, count, 10)
	prefix = append(prefix, '\t')
	return writeAll(prefix) && writeAll(text)
}

func main() {
	buf := make([]byte, 8192)
	prev, cur := line{}, line{}
	for {
		n, err := syscall.Read(syscall.Stdin, buf)
		if err != nil {
			println("uniqcount: read failed")
			return
		}
		eof := n == 0
		if eof {
			if len(cur.text) == 0 {
				break
			}
			// Complete an unterminated final line.
			buf[0] = '\n'
			n = 1
		}
		for i, b := range buf {
			if i == n {
				break
			}
			cur.text = append(cur.text, b)
			if b != '\n' {
				continue
			}
			if bytes.Equal(prev.text, cur.text) {
				prev.count++
			} else {
				if prev.count > 0 && !emit(prev.text, prev.count) {
					println("uniqcount: write failed")
					return
				}
				cur.count = 1
				prev, cur = cur, prev
			}
			cur.text = cur.text[:0]
		}
		if eof {
			break
		}
	}
	if prev.count > 0 && !emit(prev.text, prev.count) {
		println("uniqcount: write failed")
	}
}
