// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func f(r rune) bool     { return 0xd800 <= r && r < 0xe000 }
func dead(s string) int { return len(s) }
func main() {
	if f(0xd801) && !f(127) {
		println("ok")
	}
}
