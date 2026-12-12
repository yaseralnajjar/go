// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "example.org/returned/leaf"

func main() {
	var cell, sum int64
	for i := range 1_000_000 {
		*leaf.Keep(&cell) = int64(i)
		sum += cell
	}
	if sum == 499999500000 {
		println("ok")
	}
}
