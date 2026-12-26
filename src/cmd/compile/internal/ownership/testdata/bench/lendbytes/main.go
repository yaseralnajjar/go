// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

//go:noinline
func sum(p []byte) int {
	n := 0
	for _, b := range p {
		n += int(b)
	}
	return n
}

//go:noinline
func read(s string) int {
	return sum([]byte(s))
}

func main() {
	// Each call reads the same owned snapshot. No second buffer is
	// needed, even if the ordinary stack buffer would be too small.
	input := strings.Repeat("a\xff", 2048)
	total := 0
	for range 32768 {
		total += read(input)
	}
	if total == 32768*2048*(97+255) {
		println("ok")
	}
}
