// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command editdist computes byte-wise Levenshtein distances for pairs of
// tab-separated fields on standard input. Each field can hold 4095 bytes.
package main

import (
	"strconv"
	"syscall"
)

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

const maxField = 4095

// distance keeps two rows. Each pass reads the preceding row and
// writes the next one, including the cost of an empty prefix.
func distance(a, b []byte) int {
	size := len(b) + 1
	if size < 1 || size > maxField+1 {
		return -1
	}
	left := make([]int, size)
	right := make([]int, size)
	for j := range left {
		left[j] = j
	}
	var prev, cur []int
	for i, x := range a {
		if i&1 == 0 {
			prev = left
			cur = right
		} else {
			prev = right
			cur = left
		}
		cur[0] = i + 1
		for j, y := range b {
			d := 0
			if x != y {
				d = 1
			}
			cur[j+1] = min(cur[j]+1, prev[j+1]+1, prev[j]+d)
		}
	}
	if len(a)&1 == 0 {
		return left[len(b)]
	}
	return right[len(b)]
}

func emit(a, b []byte) bool {
	n := distance(a, b)
	if n < 0 {
		return false
	}
	buf := make([]byte, 0, 24)
	buf = strconv.AppendUint(buf, uint64(n), 10)
	buf = append(buf, '\n')
	return writeAll(buf)
}

func main() {
	buf := make([]byte, 8192)
	var left, right []byte
	second := false
	for {
		n, err := syscall.Read(syscall.Stdin, buf)
		if err != nil {
			println("editdist: read failed")
			return
		}
		if n == 0 {
			if !second && len(left) == 0 {
				return
			}
			buf[0] = '\n'
			n = 1
		}
		for _, b := range buf[:n] {
			switch b {
			case '\t':
				if second {
					println("editdist: extra tab")
					return
				}
				second = true
			case '\n':
				if !second {
					println("editdist: missing tab")
					return
				}
				if !emit(left, right) {
					println("editdist: output failed")
					return
				}
				left = left[:0]
				right = right[:0]
				second = false
			default:
				if second {
					if len(right) >= maxField {
						println("editdist: field too long")
						return
					}
					right = append(right, b)
				} else {
					if len(left) >= maxField {
						println("editdist: field too long")
						return
					}
					left = append(left, b)
				}
			}
		}
	}
}
