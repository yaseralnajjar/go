// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "bytes"

//go:noinline
func check(n int) bool {
	if n < 8 || n > 16384 {
		return false
	}
	s := make([]byte, n)
	for i := range s {
		s[i] = 'x'
	}
	if len(s) < 8 {
		return false
	}
	s[0], s[1] = ' ', '['
	s[len(s)-2], s[len(s)-1] = ']', ' '
	left := []byte{'['}
	right := []byte{']'}
	for i := range 1 << 16 {
		content := bytes.TrimSpace(s)
		tail := bytes.TrimPrefix(content, left)
		body := bytes.TrimSuffix(tail, right)
		if len(body) != n-4 || cap(body) != n-2 || len(body) == 0 {
			return false
		}
		body[0] = byte(i)
		if s[2] != byte(i) {
			return false
		}
	}
	return true
}

func main() {
	if check(8193) {
		println("ok")
	}
}
