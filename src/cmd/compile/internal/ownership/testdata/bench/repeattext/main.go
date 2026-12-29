// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

// Exercise different copy lengths and both even and odd repeat counts.
// Each result is used again after taking an independent copy.
func main() {
	var total int
	for i := range 1024 {
		s := strings.Repeat("a\x00\xffz", 4096+i)
		t := strings.Clone(s)
		if s != t || len(t) != 4*(4096+i) {
			return
		}
		total += len(t)
	}
	if total != 4*(1024*4096+1024*1023/2) {
		return
	}
	println("ok")
}
