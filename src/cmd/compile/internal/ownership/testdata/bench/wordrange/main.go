// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

func count(s string) int {
	total := 0
	for _, row := range strings.Split(s, ";") {
		for _, word := range strings.Fields(row) {
			if word == "end" {
				return total
			}
			if word == "#" {
				continue
			}
			total += len(word)
		}
	}
	return total
}

func main() {
	n := 0
	for range 16384 {
		n += count("red # green;blue end;ignored")
		n += count("a b; c d")
	}
	if n == 16*16384 {
		println("ok")
	}
}
