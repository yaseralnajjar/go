// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

func parse(row string) int {
	parts := strings.SplitN(row, "=", 2)
	if len(parts) != 2 || parts[0] != "colors" {
		return 0
	}
	payload := parts[1]
	words := strings.Fields(payload)
	text := strings.Join(words, ",")
	if text != "green,red,blue" {
		return 0
	}
	return len(words)
}

func main() {
	total := 0
	for range 32768 {
		total += parse("colors=green\tred\u2003blue  ")
	}
	if total == 3*32768 {
		println("ok")
	}
}
