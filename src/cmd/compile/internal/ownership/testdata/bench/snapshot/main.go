// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func matches(s string, key byte) bool {
	return len(s) == 81 && s[0] == key && s[16] == ':' && s[17] == key
}

func main() {
	b := make([]byte, 64)
	for i := range 100_000 {
		b[0] = byte(i)
		s := string(b)
		left := s[:16]
		b[0]++
		joined := left + ":" + s
		if !matches(joined, byte(i)) {
			return
		}
	}
	println("ok")
}
