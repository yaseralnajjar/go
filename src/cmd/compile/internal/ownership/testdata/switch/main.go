// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func seed(id int) int { return 73*id + 29 }

func verify(id, round int, p *int) bool {
	if *p != seed(id) {
		return false
	}
	if id == 1 {
		if round == 0 {
			println("A0")
		}
		if round == 1 {
			println("A1")
		}
		if round == 2 {
			println("A2")
		}
	}
	if id == 2 {
		if round == 0 {
			println("B0")
		}
		if round == 1 {
			println("B1")
		}
		if round == 2 {
			println("B2")
		}
	}
	return true
}

// Keep a checked frame below the trampoline after each resume.
const width = 2048

func fill(p *[width]byte) { p[width-1] = 42 }
func main() {
	var a [width]byte
	fill(&a)
	if a[width-1] != 42 {
		println("bad")
	}
}
