// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func mask(src []byte, key byte) string {
	b := make([]byte, len(src))
	copy(b, src)
	if len(b) != 0 {
		b[0] ^= key
	}
	return string(b)
}

func main() {
	var b [8193]byte
	b[8192] = 42
	for i := range 4096 {
		s := mask(b[:], byte(i))
		if len(s) != len(b) || s[0] != byte(i) || s[8192] != 42 {
			return
		}
	}
	println("ok")
}
