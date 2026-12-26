// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func main() {
	for range 1000000 {
		m := make(map[int]int)
		m[1] = 5
		clear(m)
		if len(m) != 0 {
			return
		}
		m[1] = 1
		if m[1] != 1 {
			return
		}
	}
	println("ok")
}
