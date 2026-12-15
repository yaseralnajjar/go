// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

// Append immutable headers in pairs across size classes. Neither the
// separator nor the shared input needs an allocation per element.
func render(s string, n int) int {
	var a []string
	for range n {
		a = append(a, s, "x")
	}
	row := strings.Join(a, ":")
	return len(row)
}

func main() {
	total := 0
	for i := range 4096 {
		total += render("sample", 32+i%96)
	}
	if total == 2917376 {
		println("ok")
	}
}
