// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "encoding/hex"

func main() {
	src := make([]byte, 1024)
	dst := make([]byte, 2048)
	for i := range src {
		src[i] = byte(i)
	}
	for n := range 4096 {
		src[0] = byte(n)
		s := hex.EncodeToString(src)
		if hex.Encode(dst, src) != len(s) || len(s) != 2048 {
			return
		}
		for i := range 2048 {
			if s[i] != dst[i] {
				return
			}
		}
	}
	println("ok")
}
