// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

func main() {
	matches := 0
	for i := range 1 << 18 {
		var a, b string
		switch i & 3 {
		case 0:
			a, b = "Content-Encoding", "content-encoding"
		case 1:
			a, b = "Kelvin_Σ", "kelvin_ς"
		case 2:
			a, b = "ERR\xff\xe0", "err��"
		case 3:
			a, b = "Straße", "STRASSE"
		}
		if strings.EqualFold(a, b) {
			matches++
		}
	}
	if matches == 3<<16 {
		println("ok")
	}
}
