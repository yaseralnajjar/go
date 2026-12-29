// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "unicode/utf8"

func scan() uint64 {
	b := make([]byte, 1<<17)
	for i := range b {
		if i&1 == 0 {
			b[i] = byte(i >> 9)
		} else {
			b[i] = byte(i >> 1)
		}
	}
	var h uint64
	for range 32 {
		for i := range b {
			r, n := utf8.DecodeRune(b[i:])
			h = h*1099511628211 ^ uint64(r)<<8 ^ uint64(n)
		}
	}
	return h
}

func main() {
	if scan() == 13090460533096022016 {
		println("ok")
	}
}
