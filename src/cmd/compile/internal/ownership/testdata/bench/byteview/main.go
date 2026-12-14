// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func equal(a, b string) bool { return a == b }

func main() {
	const size = 4096
	const rounds = 1 << 13
	a := make([]byte, size)
	b := make([]byte, size)
	same := 0
	for i := range rounds {
		b[size-1] = byte(i)
		if equal(string(a), string(b)) {
			same++
		}
	}
	if same == rounds/256 {
		println("ok")
	}
}
