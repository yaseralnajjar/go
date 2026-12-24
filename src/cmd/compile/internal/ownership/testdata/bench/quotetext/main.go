// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strconv"

func main() {
	const text = "HTTP/1.1 \t\"☃\"\\\xff\n\u2028"
	const rounds = 32768
	total := 0
	for range rounds {
		a := strconv.Quote(text)
		b := strconv.QuoteToASCII(text)
		c := strconv.QuoteToGraphic(text)
		total += len(a) + len(b) + len(c)
	}
	// The ASCII form escapes the three-byte snowman with six bytes.
	if total == rounds*(34+37+34) {
		println("ok")
	}
}
