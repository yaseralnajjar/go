// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "unicode"

func main() {
	n := 0
	for i := range 0x110000 {
		if unicode.IsDigit(rune(i)) {
			n++
		}
	}
	// Unicode 17.0.0 in Go 1.27.5.
	if n == 770 {
		println("ok")
	}
}
