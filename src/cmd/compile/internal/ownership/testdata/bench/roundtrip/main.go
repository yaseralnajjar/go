// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func transform(s string, key byte) string {
	b := []byte(s)
	if len(b) != 0 {
		b[0] ^= key
	}
	return string(b)
}

func main() {
	b := make([]byte, 8193)
	b[8192] = 42
	src := string(b)
	for i := range 4096 {
		s := transform(src, byte(i))
		if len(s) != 8193 || s[0] != byte(i) || s[8192] != 42 {
			return
		}
	}
	if len(src) == 8193 && src[0] == 0 {
		println("ok")
	}
}
