// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command unhex decodes hexadecimal input, ignoring ASCII whitespace.
// On the first invalid digit it writes the complete bytes decoded so far.
package main

import (
	"errors"
	"syscall"
)

// A negative high nibble starts a new byte. A nonnegative one survives
// whitespace and short reads, including a split between two digits.
func decode(src []byte, high int) ([]byte, int, error) {
	var out []byte
	for _, c := range src {
		var v int
		switch {
		case '0' <= c && c <= '9':
			v = int(c - '0')
		case 'a' <= c && c <= 'f':
			v = 10 + int(c-'a')
		case 'A' <= c && c <= 'F':
			v = 10 + int(c-'A')
		case c == ' ' || '\t' <= c && c <= '\r':
			continue
		default:
			return out, high, errors.New("invalid digit")
		}
		if high < 0 {
			high = v
		} else {
			out = append(out, byte(high<<4|v))
			high = -1
		}
	}
	return out, high, nil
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
	buf := make([]byte, 32768)
	high := -1
	for {
		n, err := syscall.Read(syscall.Stdin, buf)
		if err != nil {
			println("unhex: read failed")
			return
		}
		if n == 0 {
			if high >= 0 {
				println("unhex: incomplete byte")
			}
			return
		}
		out, next, problem := decode(buf[:n], high)
		if !write(out) {
			println("unhex: write failed")
			return
		}
		if problem != nil {
			println("unhex:", problem.Error())
			return
		}
		high = next
	}
}
