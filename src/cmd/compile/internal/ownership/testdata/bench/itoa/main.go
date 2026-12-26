// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strconv"

func main() {
	var sum uint64
	var x uint64
	for range 100_000 {
		x = x*6364136223846793005 + 1
		s := strconv.Itoa(int(x))
		for j := range len(s) {
			sum = sum*31 + uint64(s[j])
		}
	}
	if sum == 4384707028962218103 {
		println("ok")
	}
}
