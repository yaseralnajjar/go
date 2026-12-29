// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "unicode/utf8"

func main() {
	buf := make([]byte, 1<<17)
	for i := range buf {
		buf[i] = byte(i & 127)
	}
	count := 0
	for i := range 512 {
		// Force every validation to read the last byte.
		buf[len(buf)-1] = byte(127 + i%2)
		if utf8.Valid(buf) {
			count++
		}
	}
	if count == 256 {
		println("ok")
	}
}
