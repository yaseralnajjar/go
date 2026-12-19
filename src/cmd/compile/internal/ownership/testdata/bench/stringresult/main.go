// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func join(prefix, s string) string {
	return prefix + ":" + s
}

//go:noinline
func format(b []byte) string {
	s := string(b)
	return join("row", s)
}

func main() {
	b := make([]byte, 64)
	for i := range 100_000 {
		b[0] = byte(i)
		row := format(b)
		b[0]++
		if len(row) != 68 || row[:4] != "row:" || row[4] != byte(i) {
			return
		}
	}
	println("ok")
}
