// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func sum(n int) int {
	if n == 0 {
		return 0
	}
	return n + sum(n-1)
}
func main() {
	if sum(3) == 6 {
		println("ok")
	}
}
