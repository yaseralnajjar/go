// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func fill(n, capacity int) bool {
	if n < 4 || n > capacity || capacity > 4096 {
		return false
	}
	buf := make([]byte, n, capacity)
	for i := range buf {
		buf[i] = byte(i + n)
	}
	prefix := buf[:4:4]
	part := prefix[1:]
	for i, x := range part {
		if x != byte(n+i+1) {
			return false
		}
	}
	buf = append(buf, part...)
	return len(buf) == n+3
}

func main() {
	for i := range 1 << 15 {
		n := 512 + i&1023
		if !fill(n, n+i&7) {
			return
		}
	}
	println("ok")
}
