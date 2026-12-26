// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "unicode/utf8"

func main() {
	var buf [utf8.UTFMax]byte
	b := make([]byte, 0, 4*(utf8.MaxRune+1))
	for r := range utf8.MaxRune + 1 {
		n := utf8.EncodeRune(buf[:], rune(r))
		if 0 < n && n <= len(buf) {
			b = append(b, buf[:n]...)
		}
	}
	// Invalid surrogate code points encode to the three-byte RuneError.
	if len(b) == 128+(2048-128)*2+(65536-2048)*3+(0x110000-65536)*4 {
		println("ok")
	}
}
