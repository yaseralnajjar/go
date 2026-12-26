// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "encoding/hex"

//go:noinline
func encode(dst, src []byte) bool {
	if len(src) > len(dst)/2 {
		return false
	}
	return hex.Encode(dst, src) == len(dst)
}

func run(a, b, src []byte, pick bool) bool {
	var dst []byte
	if pick {
		dst = a
	} else {
		dst = b
	}
	if !encode(dst, src) {
		return false
	}
	return len(dst) > 0
}

func main() {
	a := make([]byte, 2048)
	b := make([]byte, 2048)
	src := make([]byte, 1024)
	for i := range 4096 {
		src[0] = byte(i)
		if !run(a, b, src, i&1 == 0) {
			return
		}
	}
	if string(a[:2]) == "fe" && string(b[:2]) == "ff" {
		println("ok")
	}
}
